// The opt-in UDP RADIUS listener (plan item B5).
//
// Original work for tollgate-module-basic-go; not derived from tollgate-auth,
// which runs as a FreeRADIUS exec module and never owns a socket. This file
// wires the derived handlers (auth.go, accounting.go) to the network, and owns
// exactly three policies:
//
//   - OFF BY DEFAULT. Start returns (nil, nil) when the config is not enabled,
//     so a caller that always calls Start still opens no port. This is the
//     startup gate the plan requires (D5): radius.enabled=false means no
//     listener, not a listener that rejects.
//   - LOOPBACK BY DEFAULT. An unset Listen binds 127.0.0.1:1812 (Mode A,
//     hostapd on the same box). A non-loopback address is an explicit operator
//     choice (Mode B), never the default.
//   - DROP, DON'T FAULT. A datagram that is rate-limited, from an unknown NAS,
//     undecodable, unauthenticatable, or of an unsupported code is dropped
//     without a response (RFC 2865 §3 / RFC 2866 §3 silent discard). The read
//     loop never returns on a bad packet; only a socket error or Close ends it.
//
// Nothing here logs a token or a shared secret: the only values the optional
// logger ever sees are source addresses, drop reasons and counts.
package radiusserver

import (
	"fmt"
	"net"
	"net/netip"
	"sync"
)

const (
	// DefaultListen is the loopback-only bind used when Listen is unset.
	DefaultListen = "127.0.0.1:1812"
	// DefaultMaxConcurrent bounds the requests being handled at once. Each
	// accepted Access-Request can mean a mint call, so an unbounded goroutine
	// per datagram would be an amplifier, not a server.
	DefaultMaxConcurrent = 32
)

// Config is the listener's opt-in configuration. The caller maps the module's
// radius.* keys onto it; this package never reads a config file itself.
type Config struct {
	Enabled     bool
	Listen      string
	Mode        string
	SessionUnit string
	// MaxConcurrent bounds in-flight handlers. Zero means DefaultMaxConcurrent.
	MaxConcurrent int
}

// Deps is what the listener needs but does not own. Auth is required;
// Accounting is optional (a server without it answers Access-Requests and
// drops Accounting-Requests); Secrets is required, though it may be empty
// (no secrets, no service). Limiter may be nil to disable rate limiting.
type Deps struct {
	Auth       *Authenticator
	Accounting *AccountingHandler
	Secrets    *Secrets
	Limiter    *Limiter
	// Logf receives non-secret diagnostics (source address, drop reason). Nil
	// disables logging. It is injected rather than a package logger so this
	// module keeps its zero-dependency shape.
	Logf func(format string, args ...any)
}

// Server is a bound UDP RADIUS responder. Construct it with Start, run Serve
// (usually in a goroutine), and stop it with Close.
type Server struct {
	auth    *Authenticator
	acct    *AccountingHandler
	secrets *Secrets
	limiter *Limiter
	log     func(format string, args ...any)

	conn   *net.UDPConn
	sem    chan struct{}
	closed chan struct{}

	closeOnce sync.Once
	closeErr  error
	wg        sync.WaitGroup
}

// Start applies the startup gate and, when enabled, binds the listen socket.
// A disabled config returns (nil, nil): no socket, no error. Binding happens
// here, synchronously, so a bad address or a taken port is a startup error the
// operator sees rather than a goroutine that dies quietly.
func Start(cfg Config, deps Deps) (*Server, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.Mode != "" && cfg.Mode != "pap" {
		return nil, fmt.Errorf("radius: unsupported mode %q (only \"pap\" is supported)", cfg.Mode)
	}
	if cfg.SessionUnit != "" && cfg.SessionUnit != "time" {
		return nil, fmt.Errorf("radius: unsupported session_unit %q (only \"time\" is supported)", cfg.SessionUnit)
	}
	if deps.Auth == nil {
		return nil, fmt.Errorf("radius: an Access-Request handler is required")
	}
	if deps.Secrets == nil {
		return nil, fmt.Errorf("radius: a per-NAS secrets table is required (empty is allowed, nil is not)")
	}
	listen := listenAddress(cfg)
	addr, err := net.ResolveUDPAddr("udp", listen)
	if err != nil {
		return nil, fmt.Errorf("radius: invalid listen address %q: %w", listen, err)
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("radius: cannot bind %s: %w", listen, err)
	}
	maxConcurrent := cfg.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = DefaultMaxConcurrent
	}
	return &Server{
		auth:    deps.Auth,
		acct:    deps.Accounting,
		secrets: deps.Secrets,
		limiter: deps.Limiter,
		log:     deps.Logf,
		conn:    conn,
		sem:     make(chan struct{}, maxConcurrent),
		closed:  make(chan struct{}),
	}, nil
}

// listenAddress applies the loopback-by-default rule: an unset Listen is
// 127.0.0.1:1812, never a wildcard address.
func listenAddress(cfg Config) string {
	if cfg.Listen == "" {
		return DefaultListen
	}
	return cfg.Listen
}

// Addr returns the bound address. After Start with Listen "127.0.0.1:0" this
// is how a caller learns the ephemeral port.
func (s *Server) Addr() net.Addr { return s.conn.LocalAddr() }

// Serve reads datagrams until Close or a socket error. Each datagram is
// handled on its own goroutine, bounded by the semaphore; when the server is
// saturated the datagram is dropped rather than queued, because a NAS that
// gets no answer retransmits anyway.
func (s *Server) Serve() error {
	buf := make([]byte, MaxPacketLen)
	for {
		n, src, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-s.closed:
				s.wg.Wait()
				return nil
			default:
				return fmt.Errorf("radius: read: %w", err)
			}
		}
		if n == 0 {
			continue
		}
		raw := make([]byte, n)
		copy(raw, buf[:n])
		s.submit(raw, src)
	}
}

// ServeLogged runs Serve and reports a terminal (non-shutdown) error through
// the configured logger, so a caller's goroutine is a single statement.
func (s *Server) ServeLogged() {
	if err := s.Serve(); err != nil {
		s.logf("radius: listener stopped: %v", err)
	}
}

// submit hands one datagram to a bounded worker, or drops it when saturated.
func (s *Server) submit(raw []byte, src *net.UDPAddr) {
	select {
	case s.sem <- struct{}{}:
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-s.sem }()
			s.dispatch(raw, src)
		}()
	default:
		s.logf("radius: dropping datagram from %s: %d requests already in flight", src, cap(s.sem))
	}
}

// dispatch rate-limits, selects the NAS secret by source address, and writes
// the response if the handler produced one.
func (s *Server) dispatch(raw []byte, src *net.UDPAddr) {
	if s.limiter != nil && !s.limiter.Allow(src.IP.String()) {
		return
	}
	addr, ok := netip.AddrFromSlice(src.IP)
	if !ok {
		return
	}
	secret, ok := s.secrets.SecretFor(addr)
	if !ok {
		s.logf("radius: dropping datagram from %s: no shared secret for that source", src.IP)
		return
	}
	resp := s.handle(raw, secret)
	if resp == nil {
		return
	}
	if _, err := s.conn.WriteToUDP(resp, src); err != nil {
		s.logf("radius: could not send response to %s: %v", src, err)
	}
}

// handle turns a datagram into response bytes, or nil to drop. It performs no
// I/O, so every branch is testable without a socket.
func (s *Server) handle(raw []byte, secret []byte) []byte {
	pkt, err := Decode(raw)
	if err != nil {
		return nil
	}
	switch pkt.Code {
	case CodeAccessRequest:
		resp, err := s.auth.HandleAccessRequest(pkt, secret)
		if err != nil {
			return nil
		}
		return encodeResponse(resp)
	case CodeAccountingRequest:
		if s.acct == nil {
			return nil
		}
		resp, err := s.acct.HandleAccountingRequest(raw, secret)
		if err != nil {
			return nil
		}
		return encodeResponse(resp)
	default:
		return nil
	}
}

func encodeResponse(p *Packet) []byte {
	if p == nil {
		return nil
	}
	data, err := p.Encode()
	if err != nil {
		return nil
	}
	return data
}

// Close stops the listener and waits for in-flight handlers to finish. It is
// safe to call more than once: only the first call closes the socket, and
// every call returns that first call's result.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.closeErr = s.conn.Close()
	})
	s.wg.Wait()
	return s.closeErr
}

func (s *Server) logf(format string, args ...any) {
	if s.log != nil {
		s.log(format, args...)
	}
}
