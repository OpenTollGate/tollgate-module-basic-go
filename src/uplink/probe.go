package uplink

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Target is one probe destination. Class is a category (reported as
// endpoint_class), never a reusable host: the address may rotate, the class is
// what the envelope records.
type Target struct {
	Class  string
	URL    string // absolute URL for the HTTP step
	Host   string // host:port for the TCP step
	Family string // "ipv4" or "ipv6"
}

// Dialer binds an outbound connection to a source address. This is the whole
// point of the package: an unbound dialer measures the router's own egress,
// which in a reselling router is a different path from the customer's.
type Dialer interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

// BoundDialer is a Dialer that can prove which source address it dials from.
// NewPathBoundProber accepts only this type, so a prober cannot be constructed
// from an arbitrary dialer that happens to compile.
//
// Limitation, stated so nobody over-reads the guarantee: binding a source
// address selects the origin of the socket. On Linux it does not by itself make
// a locally-reachable destination unreachable — connecting to a loopback
// listener from a non-loopback source succeeds. Isolation between the customer
// path and the router's own uplink is a routing/interface property, not a
// property of this interface. What the binding does guarantee is that the
// observation was made from a named address, and that the envelope can say
// which one.
type BoundDialer interface {
	Dialer
	Source() net.IP
}

// boundDialer is the only concrete BoundDialer this package builds.
type boundDialer struct {
	src *net.TCPAddr
	d   *net.Dialer
}

func (b *boundDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return b.d.DialContext(ctx, network, addr)
}

// Source returns the address every connection originates from.
func (b *boundDialer) Source() net.IP { return b.src.IP }

// SourceBoundDialer returns a BoundDialer whose every connection originates
// from localAddr.
func SourceBoundDialer(localAddr string, timeout time.Duration) (BoundDialer, error) {
	ip := net.ParseIP(localAddr)
	if ip == nil {
		return nil, fmt.Errorf("uplink: source address %q is not an IP", localAddr)
	}
	if ip.IsLoopback() || ip.IsUnspecified() {
		// A loopback or unspecified source cannot represent a forwarded
		// customer path; accepting it would let a local-only probe pass.
		return nil, fmt.Errorf("uplink: source address %q cannot represent a customer path", localAddr)
	}
	return &boundDialer{
		src: &net.TCPAddr{IP: ip},
		d:   &net.Dialer{LocalAddr: &net.TCPAddr{IP: ip}, Timeout: timeout},
	}, nil
}

// ErrUnboundDialer is returned when a prober is asked to decide delivery with
// a dialer that does not bind a source address.
var ErrUnboundDialer = errors.New("uplink: refusing to decide delivery with an unbound dialer")

// ProbeConfig is the bounded work one observation may do. Every field is a
// ceiling, so a black-holed path costs a bounded amount of time.
type ProbeConfig struct {
	Dialer       BoundDialer
	Timeout      time.Duration
	Attempts     int
	MaxBodyBytes int64
	// ExpectBody, when non-empty, must appear in the first MaxBodyBytes of the
	// response. A 200 with an unexpected body is not delivery: captive portals
	// and error pages answer 200.
	ExpectBody string
}

func (c ProbeConfig) withDefaults() ProbeConfig {
	if c.Timeout <= 0 {
		c.Timeout = 5 * time.Second
	}
	if c.Attempts <= 0 {
		c.Attempts = 1
	}
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = 4096
	}
	return c
}

// PathBoundProber measures the customer path from a bound source address.
type PathBoundProber struct {
	cfg ProbeConfig
}

// NewPathBoundProber constructs a prober. It refuses a nil or unbound dialer
// rather than producing evidence that cannot be trusted.
func NewPathBoundProber(cfg ProbeConfig) (*PathBoundProber, error) {
	if cfg.Dialer == nil {
		return nil, ErrUnboundDialer
	}
	// A nil interface holding a non-BoundDialer is impossible to express once
	// the field has this type, which is the point: the fence is the compiler,
	// not a comment.
	if cfg.Dialer.Source() == nil {
		return nil, ErrUnboundDialer
	}
	return &PathBoundProber{cfg: cfg.withDefaults()}, nil
}

// Probe runs one bounded observation of target from the bound source. It
// returns a CustomerPath whose Attempts counts the round-trips made, never
// more than cfg.Attempts.
func (p *PathBoundProber) Probe(ctx context.Context, target Target) CustomerPath {
	cp := CustomerPath{
		EndpointClass: target.Class,
		AddressFamily: target.Family,
	}
	for i := 0; i < p.cfg.Attempts; i++ {
		cp.Attempts++
		cp.DNS = p.step(ctx, func(ctx context.Context) StepResult {
			return p.probeDNS(ctx, target)
		})
		cp.TCP = p.step(ctx, func(ctx context.Context) StepResult {
			return p.probeTCP(ctx, target)
		})
		cp.HTTP = p.step(ctx, func(ctx context.Context) StepResult {
			return p.probeHTTP(ctx, target)
		})
		// One successful attempt is enough; retrying a working path only
		// inflates bytes.
		if DeriveDeliveryState(cp) == StateUp {
			return cp
		}
	}
	return cp
}

func (p *PathBoundProber) step(ctx context.Context, fn func(context.Context) StepResult) StepResult {
	cctx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()
	return fn(cctx)
}

func (p *PathBoundProber) probeDNS(ctx context.Context, target Target) StepResult {
	start := time.Now()
	if target.Host == "" {
		return StepResult{}
	}
	host, _, err := net.SplitHostPort(target.Host)
	if err != nil {
		host = target.Host
	}
	// Resolution is a distinct step from connect: a captive DNS that answers
	// for everything is a failure mode worth seeing on its own.
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	elapsed := time.Since(start).Milliseconds()
	if err != nil || len(addrs) == 0 {
		return StepResult{TimeMS: elapsed}
	}
	return StepResult{OK: true, TimeMS: elapsed}
}

func (p *PathBoundProber) probeTCP(ctx context.Context, target Target) StepResult {
	addr := target.Host
	if addr == "" {
		urlHost := stripScheme(target.URL)
		if urlHost == "" {
			return StepResult{}
		}
		addr = urlHost
	}
	start := time.Now()
	conn, err := p.cfg.Dialer.DialContext(ctx, "tcp", addr)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		return StepResult{TimeMS: elapsed}
	}
	_ = conn.Close()
	return StepResult{OK: true, TimeMS: elapsed}
}

func (p *PathBoundProber) probeHTTP(ctx context.Context, target Target) StepResult {
	if target.URL == "" {
		return StepResult{}
	}
	tr := &http.Transport{
		DialContext:     p.cfg.Dialer.DialContext,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   p.cfg.Timeout,
		// A redirect to a captive portal is not delivery; surface it as a
		// failed step instead of following it.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
	if err != nil {
		return StepResult{}
	}
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		return StepResult{TimeMS: elapsed}
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, p.cfg.MaxBodyBytes))
	res := StepResult{TimeMS: elapsed, Bytes: int64(len(body))}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return res
	}
	if p.cfg.ExpectBody != "" && !containsBody(body, p.cfg.ExpectBody) {
		// Bytes moved, so the byte count is honest, but the content is not
		// what was asked for: not delivery.
		return res
	}
	res.OK = true
	return res
}

func stripScheme(raw string) string {
	for _, p := range []string{"https://", "http://"} {
		if len(raw) > len(p) && raw[:len(p)] == p {
			rest := raw[len(p):]
			for i := 0; i < len(rest); i++ {
				if rest[i] == '/' {
					return rest[:i]
				}
			}
			return rest
		}
	}
	return ""
}

func containsBody(body []byte, want string) bool {
	if want == "" {
		return true
	}
	return len(body) >= len(want) && indexOf(body, want) >= 0
}

func indexOf(body []byte, want string) int {
	for i := 0; i+len(want) <= len(body); i++ {
		match := true
		for j := 0; j < len(want); j++ {
			if body[i+j] != want[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
