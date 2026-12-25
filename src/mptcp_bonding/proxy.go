// Built-in Shadowsocks-over-MPTCP LAN data path for the bond.
//
// The bond is proxy-terminated: LAN traffic is steered with nftables TPROXY
// into a local transparent proxy, and that proxy dials the de-aggregation peer
// over an MPTCP socket. Keeping this datapath inside tollgate-wrt makes the
// documented configuration turnkey and removes an external proxy dependency:
//
//   - standard Shadowsocks AEAD (password -> EVP_BytesToKey), as used by
//     Shadowsocks-libev/rust servers and tg-mptcp-server; and
//   - OMR's raw base64 key format (key_format=base64-key), used by
//     OpenMPTCProuter's patched shadowsocks-libev peers.
//
// The outbound dialer uses Go's SetMultipathTCP(true), so the kernel creates
// the additional subflows from the endpoints registered by ApplyScript. A
// TPROXY listener (IP_TRANSPARENT) and a loopback SOCKS5 listener are served
// from the daemon process. The credential is held only in memory; it is never
// written to disk, an environment variable, a command line or the non-secret
// active-selection state file.
package mptcp_bonding

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	DefaultTproxyPort = 1082
	DefaultSocksPort  = 1081
	shadowsocksChunk  = 0x3FFF
)

// ProxyPrerequisites lists the kernel package the built-in transparent proxy
// needs on OpenWrt. No external proxy binary is required.
func ProxyPrerequisites() []string {
	return []string{"kmod-nft-tproxy"}
}

type ssMethod struct {
	keyLen  int
	saltLen int
	newAEAD func(key []byte) (cipher.AEAD, error)
}

func methodParams(method string) (ssMethod, error) {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case "chacha20-ietf-poly1305":
		return ssMethod{keyLen: 32, saltLen: 32, newAEAD: chacha20poly1305.New}, nil
	case "aes-256-gcm":
		return ssMethod{keyLen: 32, saltLen: 32, newAEAD: newAESGCM}, nil
	case "aes-128-gcm":
		return ssMethod{keyLen: 16, saltLen: 16, newAEAD: newAESGCM}, nil
	default:
		return ssMethod{}, fmt.Errorf("mptcp_bonding: unsupported shadowsocks method %q", method)
	}
}

func newAESGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// deriveMasterKey turns the configured credential into the method's master
// key. password uses classic EVP_BytesToKey; base64-key decodes the raw key.
func deriveMasterKey(method, keyFormat, credential string) ([]byte, error) {
	mp, err := methodParams(method)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(credential) == "" {
		return nil, fmt.Errorf("mptcp_bonding: shadowsocks credential is empty")
	}
	if keyFormat == KeyFormatBase64Key {
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			key, err := enc.DecodeString(credential)
			if err == nil && len(key) == mp.keyLen {
				return key, nil
			}
		}
		return nil, fmt.Errorf("mptcp_bonding: key_format=base64-key requires a base64 key of %d bytes", mp.keyLen)
	}
	return evpBytesToKey(credential, mp.keyLen), nil
}

// evpBytesToKey is OpenSSL's EVP_BytesToKey MD5 key derivation used by
// classic Shadowsocks AEAD (SIP004).
func evpBytesToKey(password string, keyLen int) []byte {
	var key, prev []byte
	for len(key) < keyLen {
		h := md5.New()
		h.Write(prev)
		h.Write([]byte(password))
		prev = h.Sum(nil)
		key = append(key, prev...)
	}
	return key[:keyLen]
}

func deriveSubkey(master, salt []byte) ([]byte, error) {
	return hkdf.Key(sha1.New, master, salt, "ss-subkey", len(master))
}

type aeadStreamWriter struct {
	w      io.Writer
	aead   cipher.AEAD
	nonce  [12]byte
	buf    []byte
	header []byte
}

func incrementNonce(n *[12]byte) {
	for i := range n {
		n[i]++
		if n[i] != 0 {
			return
		}
	}
}

func (w *aeadStreamWriter) sealChunk(plain []byte) ([]byte, error) {
	if len(plain) > shadowsocksChunk {
		return nil, fmt.Errorf("shadowsocks chunk too large: %d", len(plain))
	}
	out := make([]byte, 0, 2+w.aead.Overhead()+len(plain)+w.aead.Overhead())
	var lenBytes [2]byte
	binary.BigEndian.PutUint16(lenBytes[:], uint16(len(plain)))
	encLen := w.aead.Seal(nil, w.nonce[:], lenBytes[:], nil)
	incrementNonce(&w.nonce)
	out = append(out, encLen...)
	encPayload := w.aead.Seal(nil, w.nonce[:], plain, nil)
	incrementNonce(&w.nonce)
	out = append(out, encPayload...)
	return out, nil
}

func (w *aeadStreamWriter) Write(p []byte) (int, error) {
	written := 0
	if len(w.header) > 0 {
		chunk, err := w.sealChunk(w.header)
		if err != nil {
			return 0, err
		}
		if _, err := w.w.Write(chunk); err != nil {
			return 0, err
		}
		w.header = nil
	}
	for len(p) > 0 {
		n := len(p)
		if n > shadowsocksChunk {
			n = shadowsocksChunk
		}
		chunk, err := w.sealChunk(p[:n])
		if err != nil {
			return written, err
		}
		if _, err := w.w.Write(chunk); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

type aeadStreamReader struct {
	r     io.Reader
	aead  cipher.AEAD
	nonce [12]byte
	buf   []byte
}

func (r *aeadStreamReader) readChunk() ([]byte, error) {
	overhead := r.aead.Overhead()
	lenCt := make([]byte, 2+overhead)
	if _, err := io.ReadFull(r.r, lenCt); err != nil {
		return nil, err
	}
	lenPlain, err := r.aead.Open(nil, r.nonce[:], lenCt, nil)
	if err != nil {
		return nil, fmt.Errorf("shadowsocks length decrypt: %w", err)
	}
	incrementNonce(&r.nonce)
	n := int(binary.BigEndian.Uint16(lenPlain))
	if n > shadowsocksChunk {
		return nil, fmt.Errorf("shadowsocks chunk length out of range: %d", n)
	}
	payloadCt := make([]byte, n+overhead)
	if _, err := io.ReadFull(r.r, payloadCt); err != nil {
		return nil, err
	}
	payload, err := r.aead.Open(nil, r.nonce[:], payloadCt, nil)
	if err != nil {
		return nil, fmt.Errorf("shadowsocks payload decrypt: %w", err)
	}
	incrementNonce(&r.nonce)
	return payload, nil
}

func (r *aeadStreamReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		chunk, err := r.readChunk()
		if err != nil {
			return 0, err
		}
		r.buf = chunk
		if len(r.buf) == 0 {
			continue
		}
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// encodeTargetAddress renders the SIP004 target header for host:port.
func encodeTargetAddress(target string) ([]byte, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid target port %q", portStr)
	}
	var out []byte
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			out = append(out, 0x01)
			out = append(out, ip4...)
		} else {
			out = append(out, 0x04)
			out = append(out, ip.To16()...)
		}
	} else {
		if len(host) == 0 || len(host) > 255 {
			return nil, fmt.Errorf("invalid target host %q", host)
		}
		out = append(out, 0x03, byte(len(host)))
		out = append(out, []byte(host)...)
	}
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], uint16(port))
	out = append(out, pb[:]...)
	return out, nil
}

// decodeTargetAddress parses a SIP004 target header; used by tests and the
// SOCKS target encoder inverse.
func decodeTargetAddress(b []byte) (string, error) {
	if len(b) < 1 {
		return "", errors.New("empty target")
	}
	var host string
	rest := b[1:]
	switch b[0] {
	case 0x01:
		if len(rest) < 4+2 {
			return "", errors.New("short IPv4 target")
		}
		host = net.IP(rest[:4]).String()
		rest = rest[4:]
	case 0x04:
		if len(rest) < 16+2 {
			return "", errors.New("short IPv6 target")
		}
		host = net.IP(rest[:16]).String()
		rest = rest[16:]
	case 0x03:
		if len(rest) < 1 {
			return "", errors.New("short domain target")
		}
		n := int(rest[0])
		rest = rest[1:]
		if len(rest) < n+2 {
			return "", errors.New("short domain target")
		}
		host = string(rest[:n])
		rest = rest[n:]
	default:
		return "", fmt.Errorf("unknown target atyp %d", b[0])
	}
	port := binary.BigEndian.Uint16(rest[:2])
	return net.JoinHostPort(host, strconv.Itoa(int(port))), nil
}

type shadowsocksConn struct {
	net.Conn
	method    ssMethod
	masterKey []byte
	writer    *aeadStreamWriter

	decOnce sync.Once
	decErr  error
	reader  *aeadStreamReader
}

func (c *shadowsocksConn) Write(p []byte) (int, error) {
	return c.writer.Write(p)
}

func (c *shadowsocksConn) initReader() error {
	salt := make([]byte, c.method.saltLen)
	if _, err := io.ReadFull(c.Conn, salt); err != nil {
		return err
	}
	subkey, err := deriveSubkey(c.masterKey, salt)
	if err != nil {
		return err
	}
	aead, err := c.method.newAEAD(subkey)
	if err != nil {
		return err
	}
	c.reader = &aeadStreamReader{r: c.Conn, aead: aead}
	return nil
}

func (c *shadowsocksConn) Read(p []byte) (int, error) {
	c.decOnce.Do(func() { c.decErr = c.initReader() })
	if c.decErr != nil {
		return 0, c.decErr
	}
	return c.reader.Read(p)
}

// dialShadowsocks opens a Shadowsocks AEAD stream to target via the peer over
// an MPTCP-capable TCP socket.
func dialShadowsocks(ctx context.Context, peer Peer, method, keyFormat, credential, target string) (net.Conn, error) {
	mp, err := methodParams(method)
	if err != nil {
		return nil, err
	}
	masterKey, err := deriveMasterKey(method, keyFormat, credential)
	if err != nil {
		return nil, err
	}
	header, err := encodeTargetAddress(target)
	if err != nil {
		return nil, fmt.Errorf("mptcp_bonding: target %q: %w", target, err)
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	dialer.SetMultipathTCP(true)
	raw, err := dialer.DialContext(ctx, "tcp", peer.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("mptcp_bonding: dial bond peer %s: %w", peer.Endpoint, err)
	}
	salt := make([]byte, mp.saltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		raw.Close()
		return nil, fmt.Errorf("mptcp_bonding: generate salt: %w", err)
	}
	subkey, err := deriveSubkey(masterKey, salt)
	if err != nil {
		raw.Close()
		return nil, err
	}
	aead, err := mp.newAEAD(subkey)
	if err != nil {
		raw.Close()
		return nil, err
	}
	if _, err := raw.Write(salt); err != nil {
		raw.Close()
		return nil, fmt.Errorf("mptcp_bonding: write salt: %w", err)
	}
	w := &aeadStreamWriter{w: raw, aead: aead, header: header}
	return &shadowsocksConn{
		Conn:      raw,
		method:    mp,
		masterKey: masterKey,
		writer:    w,
	}, nil
}

// proxyDialer captures the active peer and credential for one listener set.
type proxyDialer struct {
	peer       Peer
	method     string
	keyFormat  string
	credential string
}

func (d proxyDialer) Dial(ctx context.Context, target string) (net.Conn, error) {
	return dialShadowsocks(ctx, d.peer, d.method, d.keyFormat, d.credential, target)
}

func pipeAndClose(a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(a, b)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(b, a)
		done <- struct{}{}
	}()
	<-done
}

// serveSOCKS handles SOCKS5 CONNECT requests on ln.
func serveSOCKS(ctx context.Context, ln net.Listener, dial func(context.Context, string) (net.Conn, error)) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handleSOCKS(ctx, conn, dial)
	}
}

func handleSOCKS(ctx context.Context, conn net.Conn, dial func(context.Context, string) (net.Conn, error)) {
	fail := func() { conn.Close() }
	head := make([]byte, 2)
	if _, err := io.ReadFull(conn, head); err != nil || head[0] != 5 {
		fail()
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		fail()
		return
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		fail()
		return
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(conn, req); err != nil || req[0] != 5 || req[1] != 1 {
		fail()
		return
	}
	var host string
	switch req[3] {
	case 0x01:
		addr := make([]byte, 4)
		if _, err := io.ReadFull(conn, addr); err != nil {
			fail()
			return
		}
		host = net.IP(addr).String()
	case 0x04:
		addr := make([]byte, 16)
		if _, err := io.ReadFull(conn, addr); err != nil {
			fail()
			return
		}
		host = net.IP(addr).String()
	case 0x03:
		l := make([]byte, 1)
		if _, err := io.ReadFull(conn, l); err != nil {
			fail()
			return
		}
		name := make([]byte, int(l[0]))
		if _, err := io.ReadFull(conn, name); err != nil {
			fail()
			return
		}
		host = string(name)
	default:
		fail()
		return
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(conn, portBytes); err != nil {
		fail()
		return
	}
	port := binary.BigEndian.Uint16(portBytes)
	target := net.JoinHostPort(host, strconv.Itoa(int(port)))
	remote, err := dial(ctx, target)
	if err != nil {
		_, _ = conn.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		fail()
		return
	}
	if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		remote.Close()
		fail()
		return
	}
	pipeAndClose(conn, remote)
}

// serveTPROXY accepts TPROXY-redirected connections; conn.LocalAddr() is the
// original destination because the listener sets IP_TRANSPARENT.
func serveTPROXY(ctx context.Context, ln net.Listener, dial func(context.Context, string) (net.Conn, error)) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			target := c.LocalAddr().String()
			remote, err := dial(ctx, target)
			if err != nil {
				c.Close()
				return
			}
			pipeAndClose(c, remote)
		}(conn)
	}
}

// ShadowsocksApplier owns the in-process SOCKS + TPROXY proxy listeners.
type ShadowsocksApplier struct {
	cfg *Config

	// StatePath, when non-empty, receives the non-secret active selection.
	StatePath string
	// DisableTPROXY lets unit tests exercise the SOCKS listener without
	// CAP_NET_ADMIN (production leaves it false).
	DisableTPROXY bool

	mu       sync.Mutex
	cancel   context.CancelFunc
	socksLn  net.Listener
	tproxyLn net.Listener
	active   *Peer
}

func NewShadowsocksApplier(cfg *Config) *ShadowsocksApplier {
	return &ShadowsocksApplier{cfg: cfg, StatePath: DefaultStatePath}
}

func (a *ShadowsocksApplier) Start(ctx context.Context, peer Peer, credential string) error {
	if a == nil || a.cfg == nil {
		return fmt.Errorf("mptcp_bonding: shadowsocks applier has no config")
	}
	method := strings.TrimSpace(peer.Method)
	if method == "" {
		method = strings.TrimSpace(a.cfg.Method)
	}
	if method == "" {
		method = DefaultMethod
	}
	keyFormat := a.cfg.EffectiveKeyFormat()
	// Fail before binding listeners if the method/key/peer is unusable.
	if _, err := deriveMasterKey(method, keyFormat, credential); err != nil {
		return err
	}
	if _, _, err := net.SplitHostPort(peer.Endpoint); err != nil {
		return fmt.Errorf("mptcp_bonding: peer endpoint %q must be host:port", peer.Endpoint)
	}

	socksPort := a.cfg.SocksPort
	if socksPort == 0 {
		socksPort = DefaultSocksPort
	}
	tproxyPort := a.cfg.TproxyPort
	if tproxyPort == 0 {
		tproxyPort = DefaultTproxyPort
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	// Replace any previous listener set (peer switch).
	a.stopLocked()

	socksLn, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(socksPort)))
	if err != nil {
		return fmt.Errorf("mptcp_bonding: listen SOCKS 127.0.0.1:%d: %w", socksPort, err)
	}
	var tproxyLn net.Listener
	if !a.DisableTPROXY {
		tproxyLn, err = listenTPROXY(ctx, net.JoinHostPort("0.0.0.0", strconv.Itoa(tproxyPort)))
		if err != nil {
			socksLn.Close()
			return fmt.Errorf("mptcp_bonding: listen TPROXY :%d: %w", tproxyPort, err)
		}
	}
	runCtx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.socksLn = socksLn
	a.tproxyLn = tproxyLn
	p := peer
	a.active = &p
	dialer := proxyDialer{peer: peer, method: method, keyFormat: keyFormat, credential: credential}
	go serveSOCKS(runCtx, socksLn, dialer.Dial)
	if tproxyLn != nil {
		go serveTPROXY(runCtx, tproxyLn, dialer.Dial)
	}
	if a.StatePath != "" {
		state := activeSelection{
			PeerID:    peer.ID,
			Endpoint:  peer.Endpoint,
			Method:    method,
			Transport: peer.Transport,
		}
		if blob, err := json.MarshalIndent(state, "", "  "); err == nil {
			_ = writeFileAtomic(a.StatePath, blob)
		}
	}
	return nil
}

func (a *ShadowsocksApplier) Stop(ctx context.Context) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopLocked()
	return nil
}

func (a *ShadowsocksApplier) stopLocked() {
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	if a.socksLn != nil {
		_ = a.socksLn.Close()
		a.socksLn = nil
	}
	if a.tproxyLn != nil {
		_ = a.tproxyLn.Close()
		a.tproxyLn = nil
	}
	a.active = nil
}
