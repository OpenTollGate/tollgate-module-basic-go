package mptcp_bonding

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func proxyFixture() *Config {
	c := validConfig()
	c.TproxyPort = 1082
	c.SocksPort = 1081
	return c
}

func TestKeyFormatDefaultAndValidation(t *testing.T) {
	c := validConfig()
	c.KeyFormat = ""
	if got := c.EffectiveKeyFormat(); got != KeyFormatPassword {
		t.Fatalf("default key_format must be %q, got %q", KeyFormatPassword, got)
	}
	c.KeyFormat = KeyFormatBase64Key
	if err := c.Validate(); err != nil {
		t.Fatalf("base64-key must validate: %v", err)
	}
	c.KeyFormat = "bogus"
	if err := c.Validate(); err == nil {
		t.Fatal("unknown key_format must be refused")
	}
}

func TestEVPDerivationMatchesClassicShadowsocks(t *testing.T) {
	// MD5("password") is the well-known classic first block.
	key := evpBytesToKey("password", 16)
	if got := hex.EncodeToString(key); got != "5f4dcc3b5aa765d61d8327deb882cf99" {
		t.Fatalf("evpBytesToKey(password,16) wrong: %s", got)
	}
	if len(evpBytesToKey("fixture", 32)) != 32 {
		t.Fatal("32-byte derivation must return 32 bytes")
	}
}

func TestDeriveMasterKeyFormats(t *testing.T) {
	raw := bytes.Repeat([]byte{0x42}, 32)
	b64 := base64.StdEncoding.EncodeToString(raw)
	got, err := deriveMasterKey("chacha20-ietf-poly1305", KeyFormatBase64Key, b64)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("base64-key must decode to the raw key, err=%v got=%x", err, got)
	}
	if _, err := deriveMasterKey("chacha20-ietf-poly1305", KeyFormatBase64Key, "not-base64!!"); err == nil {
		t.Fatal("invalid base64 key must be refused")
	}
	// A 44-char base64 password is still a password in password mode.
	pw, err := deriveMasterKey("chacha20-ietf-poly1305", KeyFormatPassword, b64)
	if err != nil {
		t.Fatalf("password derivation: %v", err)
	}
	if bytes.Equal(pw, raw) {
		t.Fatal("password mode must use EVP_BytesToKey, not treat the string as a raw key")
	}
	if _, err := deriveMasterKey("none", KeyFormatPassword, "x"); err == nil {
		t.Fatal("unsupported method must be refused")
	}
	if _, err := deriveMasterKey("chacha20-ietf-poly1305", KeyFormatPassword, ""); err == nil {
		t.Fatal("empty credential must be refused")
	}
}

func TestTargetAddressEncodingRoundTrip(t *testing.T) {
	for _, target := range []string{"1.2.3.4:80", "[2001:db8::1]:443", "example.com:8080"} {
		enc, err := encodeTargetAddress(target)
		if err != nil {
			t.Fatalf("encode %s: %v", target, err)
		}
		dec, err := decodeTargetAddress(enc)
		if err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
		if dec != target {
			t.Errorf("round-trip %s -> %s", target, dec)
		}
	}
}

// fakeShadowsocksServer implements the server side of the Shadowsocks AEAD
// stream for tests: it reads the target chunk, then echoes every payload chunk
// back prefixed with "<target>|".
func fakeShadowsocksServer(t *testing.T, method, keyFormat, credential string) (string, func()) {
	t.Helper()
	mp, err := methodParams(method)
	if err != nil {
		t.Fatal(err)
	}
	master, err := deriveMasterKey(method, keyFormat, credential)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				clientSalt := make([]byte, mp.saltLen)
				if _, err := io.ReadFull(c, clientSalt); err != nil {
					return
				}
				ckey, err := deriveSubkey(master, clientSalt)
				if err != nil {
					return
				}
				caead, err := mp.newAEAD(ckey)
				if err != nil {
					return
				}
				reader := &aeadStreamReader{r: c, aead: caead}
				targetChunk, err := reader.readChunk()
				if err != nil {
					return
				}
				target, err := decodeTargetAddress(targetChunk)
				if err != nil {
					return
				}
				serverSalt := make([]byte, mp.saltLen)
				if _, err := io.ReadFull(rand.Reader, serverSalt); err != nil {
					return
				}
				skey, err := deriveSubkey(master, serverSalt)
				if err != nil {
					return
				}
				saead, err := mp.newAEAD(skey)
				if err != nil {
					return
				}
				if _, err := c.Write(serverSalt); err != nil {
					return
				}
				writer := &aeadStreamWriter{w: c, aead: saead}
				for {
					payload, err := reader.readChunk()
					if err != nil {
						return
					}
					if _, err := writer.Write([]byte(target + "|" + string(payload))); err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), func() { ln.Close() }
}

func TestDialShadowsocksEchoesBothKeyFormats(t *testing.T) {
	raw := bytes.Repeat([]byte{0x24}, 32)
	cases := []struct {
		name       string
		keyFormat  string
		credential string
	}{
		{"password", KeyFormatPassword, "fixture-password"},
		{"base64-key", KeyFormatBase64Key, base64.StdEncoding.EncodeToString(raw)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr, closeSrv := fakeShadowsocksServer(t, "chacha20-ietf-poly1305", tc.keyFormat, tc.credential)
			defer closeSrv()
			conn, err := dialShadowsocks(context.Background(), Peer{Endpoint: addr},
				"chacha20-ietf-poly1305", tc.keyFormat, tc.credential, "example.com:8080")
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()
			if _, err := conn.Write([]byte("hello")); err != nil {
				t.Fatalf("write: %v", err)
			}
			buf := make([]byte, 64)
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			n, err := conn.Read(buf)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if string(buf[:n]) != "example.com:8080|hello" {
				t.Errorf("echo = %q", buf[:n])
			}
		})
	}
}

func TestSOCKSInboundForwardsThroughShadowsocks(t *testing.T) {
	cred := "fixture-password"
	ssAddr, closeSS := fakeShadowsocksServer(t, "chacha20-ietf-poly1305", KeyFormatPassword, cred)
	defer closeSS()
	dialer := proxyDialer{
		peer:       Peer{Endpoint: ssAddr},
		method:     "chacha20-ietf-poly1305",
		keyFormat:  KeyFormatPassword,
		credential: cred,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveSOCKS(context.Background(), ln, dialer.Dial)

	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(conn, reply); err != nil || reply[0] != 5 || reply[1] != 0 {
		t.Fatalf("socks method reply = %v err=%v", reply, err)
	}
	host := "example.com"
	req := []byte{5, 1, 0, 3, byte(len(host))}
	req = append(req, []byte(host)...)
	req = append(req, 0, 80)
	if _, err := conn.Write(req); err != nil {
		t.Fatal(err)
	}
	connectReply := make([]byte, 10)
	if _, err := io.ReadFull(conn, connectReply); err != nil {
		t.Fatalf("socks connect reply: %v", err)
	}
	if connectReply[1] != 0 {
		t.Fatalf("socks connect failed: %v", connectReply)
	}
	if _, err := conn.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf[:n]) != "example.com:80|hi" {
		t.Errorf("response = %q", buf[:n])
	}
}

func TestShadowsocksApplierStateIsNonSecretAndStopClosesListener(t *testing.T) {
	cred := "fixture-password"
	ssAddr, closeSS := fakeShadowsocksServer(t, "chacha20-ietf-poly1305", KeyFormatPassword, cred)
	defer closeSS()
	// Pick a free port for the SOCKS listener.
	tmp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := tmp.Addr().(*net.TCPAddr).Port
	tmp.Close()

	dir := t.TempDir()
	cfg := proxyFixture()
	cfg.SocksPort = port
	cfg.Transport = TransportProxyTerminated
	applier := NewShadowsocksApplier(cfg)
	applier.DisableTPROXY = true
	applier.StatePath = filepath.Join(dir, "state.json")
	if err := applier.Start(context.Background(), Peer{ID: "p1", Endpoint: ssAddr, Method: "chacha20-ietf-poly1305", Transport: TransportProxyTerminated}, cred); err != nil {
		t.Fatalf("Start: %v", err)
	}
	state, err := os.ReadFile(applier.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(state), cred) {
		t.Error("state file must never contain the credential")
	}
	if _, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second); err != nil {
		t.Errorf("SOCKS listener not accepting before Stop: %v", err)
	}
	if err := applier.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 200*time.Millisecond); err == nil {
		t.Error("Stop must close the SOCKS listener")
	}
}

func TestShadowsocksApplierRejectsBadConfigBeforeListening(t *testing.T) {
	cfg := proxyFixture()
	cfg.KeyFormat = KeyFormatBase64Key
	applier := NewShadowsocksApplier(cfg)
	applier.DisableTPROXY = true
	applier.StatePath = ""
	if err := applier.Start(context.Background(), Peer{Endpoint: "127.0.0.1:1"}, "not-a-valid-key"); err == nil {
		t.Fatal("invalid base64-key must fail Start")
	}
	cfg = proxyFixture()
	applier = NewShadowsocksApplier(cfg)
	applier.DisableTPROXY = true
	if err := applier.Start(context.Background(), Peer{Endpoint: "127.0.0.1:1"}, ""); err == nil {
		t.Fatal("empty credential must fail Start")
	}
}
