// Package udpbond is an experimental UDP-over-bond carrier prototype:
// the outer leg is one TCP connection (which can be a kernel MPTCP socket or an
// MPTCP-capable proxy path), and length-prefixed UDP datagrams are carried
// inside it. This is NOT standard MPTCP UDP (MPTCP has no UDP mode); it is the
// explicit single-UDP-transport carrier the roadmap gates behind labgrid
// evidence, resource/cost checks and a direct fallback.
//
// Scope: one logical FIPS UDP peer per carrier connection. The server forwards
// datagrams to one fixed UDP target and returns any replies; the client binds a
// local UDP socket and forwards datagrams from local senders to that target.
// No FIPS dependency, no routing/firewall changes, no secrets.
package udpbond

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	MaxDatagram = 65535
	frameHeader = 4
)

// WriteFrame writes one length-prefixed UDP datagram.
func WriteFrame(w io.Writer, data []byte) error {
	if len(data) > MaxDatagram {
		return fmt.Errorf("datagram too large: %d (max %d)", len(data), MaxDatagram)
	}
	var hdr [frameHeader]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(data)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	_, err := w.Write(data)
	return err
}

// ReadFrame reads one length-prefixed datagram.
func ReadFrame(r io.Reader) ([]byte, error) {
	var hdr [frameHeader]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxDatagram {
		return nil, fmt.Errorf("invalid frame length %d (max %d)", n, MaxDatagram)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// Server relays framed UDP datagrams from each TCP/MPTCP connection to Target.
type Server struct {
	// Target is the fixed UDP address of the FIPS/underlay peer behind the
	// carrier. Required.
	Target *net.UDPAddr
	// UDPTimeout bounds one write? Replies are forwarded asynchronously; no
	// artificial timeout is imposed on the UDP socket itself.
	// KeepAlive is optional; zero disables TCP keepalive tuning.
	KeepAlive time.Duration
}

// Serve accepts carrier connections until ctx is cancelled or the listener
// fails. Each connection gets its own connected UDP socket to Target.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if s.Target == nil {
		return fmt.Errorf("udpbond server requires a UDP target")
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handle(ctx, conn)
	}
}

func (s *Server) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	if s.KeepAlive > 0 {
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetKeepAlive(true)
			_ = tc.SetKeepAlivePeriod(s.KeepAlive)
		}
	}
	udp, err := net.DialUDP("udp", nil, s.Target)
	if err != nil {
		return
	}
	defer udp.Close()
	frameDone := make(chan struct{})
	go func() {
		defer close(frameDone)
		for {
			data, err := ReadFrame(conn)
			if err != nil {
				return
			}
			if _, err := udp.Write(data); err != nil {
				return
			}
		}
	}()
	udpDone := make(chan struct{})
	go func() {
		defer close(udpDone)
		buf := make([]byte, MaxDatagram)
		for {
			n, err := udp.Read(buf)
			if err != nil {
				return
			}
			if err := WriteFrame(conn, buf[:n]); err != nil {
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
	case <-frameDone:
	case <-udpDone:
	}
}

// Client options.
type Client struct {
	// ServerAddr is the TCP (or MPTCP-enabled) carrier endpoint host:port.
	ServerAddr string
	// LocalUDPAddr is the local UDP listen address surfaced to the application,
	// e.g. "127.0.0.1:51820". Empty binds 127.0.0.1:0 (tests).
	LocalUDPAddr string
	// Dial optionally overrides net.Dialer.DialContext (for MPTCP-enabled
	// sockets or tests). The default is an ordinary TCP dial; MPTCP is enabled
	// by the kernel/MPTCP proxy on that TCP socket, not by this package.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// KeepAlive optional TCP keepalive period.
	KeepAlive time.Duration
}

// Run dials the carrier and serves the local UDP socket until ctx is
// cancelled or either side fails. It returns the bound local UDP address via
// LocalAddr once running (through the callback) or "" on early failure.
func (c *Client) Run(ctx context.Context, ready func(localUDPAddr string)) error {
	if c.ServerAddr == "" {
		return fmt.Errorf("udpbond client requires ServerAddr")
	}
	dial := c.Dial
	if dial == nil {
		d := &net.Dialer{Timeout: 10 * time.Second}
		dial = d.DialContext
	}
	conn, err := dial(ctx, "tcp", c.ServerAddr)
	if err != nil {
		return fmt.Errorf("dial carrier: %w", err)
	}
	defer conn.Close()
	if c.KeepAlive > 0 {
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetKeepAlive(true)
			_ = tc.SetKeepAlivePeriod(c.KeepAlive)
		}
	}
	listenAddr := c.LocalUDPAddr
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	udpAddr, err := net.ResolveUDPAddr("udp", listenAddr)
	if err != nil {
		return err
	}
	local, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return fmt.Errorf("bind local UDP: %w", err)
	}
	defer local.Close()
	if ready != nil {
		ready(local.LocalAddr().String())
	}

	var mu sync.Mutex
	senders := map[string]*net.UDPAddr{}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
			_ = local.Close()
		case <-stop:
		}
	}()

	// Local UDP -> carrier frames.
	go func() {
		buf := make([]byte, MaxDatagram)
		for {
			n, from, err := local.ReadFromUDP(buf)
			if err != nil {
				return
			}
			mu.Lock()
			senders[from.String()] = from
			mu.Unlock()
			if err := WriteFrame(conn, buf[:n]); err != nil {
				return
			}
		}
	}()

	// Carrier frames -> local UDP senders.
	for {
		data, err := ReadFrame(conn)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read carrier: %w", err)
		}
		mu.Lock()
		addrs := make([]*net.UDPAddr, 0, len(senders))
		for _, a := range senders {
			addrs = append(addrs, a)
		}
		mu.Unlock()
		for _, a := range addrs {
			if _, err := local.WriteToUDP(data, a); err != nil {
				// A vanished local consumer must not kill the carrier.
				continue
			}
		}
	}
}
