// Package mining implements the opt-in proof-of-work tariff and ehash
// settlement layer for TollGate.
//
// Two interchangeable backends sit behind the Backend interface, selected by
// the schema-backed mining.backend field (mirroring wallet.backend):
//
//   - "stratum_v1": a pure-Go Stratum V1 proxy with local share validation and
//     difficulty-weighted session credit. No mint, no bearer token, no custom
//     unit; works with the default gonuts wallet and on small routers.
//   - "stratum_v2": a bridge to an external Stratum V2 / ehash translator and
//     CDK wallet sidecar over an AF_UNIX socket. The Go binary never links
//     Rust, Noise or CDK; the sidecar owns the SV2 session and mints ehash
//     tokens into cdk-walletd.
//
// Mining is disabled by default. With mining.enabled=false the daemon starts a
// no-op backend and the plain TollGate / MPTCP / wallet behaviour is unchanged.
package mining

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

const (
	// BackendStratumV1 is the pure-Go Stratum V1 proxy with local accounting.
	BackendStratumV1 = "stratum_v1"
	// BackendStratumV2 is the external SV2/ehash translator + CDK sidecar.
	BackendStratumV2 = "stratum_v2"
)

// ErrInvalidConfig is returned when an enabled mining configuration is not
// usable. The daemon logs it and leaves the rest of TollGate running.
var ErrInvalidConfig = errors.New("invalid mining config")

// ShareCredit is one validated, pool-accepted share. EhashToken is populated
// only by the stratum_v2 sidecar path (and forwarded to TokenSink when set).
type ShareCredit struct {
	ClientMAC    string
	ClientIP     string
	Difficulty   float64
	PoolAccepted bool
	EhashToken   string
	Unit         string
}

// Stats is a point-in-time snapshot of a backend's counters.
type Stats struct {
	Connections    int64
	Submits        int64
	Accepted       int64
	Rejected       int64
	Credited       int64
	Invalid        int64
	Duplicate      int64
	CreditedBytes  uint64
	CreditedMillis uint64
	EhashTokens    int64
}

// SessionCreditor turns a validated share into local TollGate session credit.
// The adapter in main() applies the merchant's configured metric (bytes or
// milliseconds) and opens the NDS gate.
type SessionCreditor interface {
	CreditSession(macAddress string, bytes uint64, millis uint64) error
}

// MACResolver maps a client IP on the local L2 to its MAC address. Production
// uses the kernel neighbor table; tests inject a stub.
type MACResolver func(ip string) (string, error)

// TokenSink receives ehash tokens emitted by the stratum_v2 sidecar. The
// sidecar normally mints them straight into cdk-walletd; this hook lets a
// deployment observe or forward them without coupling the mining package to
// the wallet implementation.
type TokenSink func(macAddress, token, unit string) error

// Options carries the runtime seams of a backend. Nil fields fall back to the
// production implementations.
type Options struct {
	Creditor  SessionCreditor
	Resolver  MACResolver
	TokenSink TokenSink
	Dial      func(network, addr string) (net.Conn, error)
	Listen    func(network, addr string) (net.Listener, error)
}

func (o Options) dial() func(network, addr string) (net.Conn, error) {
	if o.Dial != nil {
		return o.Dial
	}
	return func(network, addr string) (net.Conn, error) {
		return net.DialTimeout(network, addr, 10*time.Second)
	}
}

func (o Options) listen() func(network, addr string) (net.Listener, error) {
	if o.Listen != nil {
		return o.Listen
	}
	return net.Listen
}

func (o Options) resolver() MACResolver {
	if o.Resolver != nil {
		return o.Resolver
	}
	return DefaultMACResolver
}

// Backend is the lifecycle shared by the Stratum V1 and Stratum V2 adapters.
type Backend interface {
	Start(ctx context.Context) error
	Stop() error
	Stats() Stats
}

// NormalizeConfig fills the opt-in defaults without enabling mining.
func NormalizeConfig(cfg config_manager.MiningConfig) config_manager.MiningConfig {
	cfg.ApplyDefaults()
	return cfg
}

// ValidateConfig checks an enabled configuration. Disabled configurations are
// always accepted so a half-written opt-in never blocks boot before the
// operator enables it.
func ValidateConfig(cfg config_manager.MiningConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if cfg.Backend != BackendStratumV1 && cfg.Backend != BackendStratumV2 {
		return fmt.Errorf("%w: backend %q must be %q or %q", ErrInvalidConfig, cfg.Backend, BackendStratumV1, BackendStratumV2)
	}
	if cfg.ListenPort < 1 || cfg.ListenPort > 65535 {
		return fmt.Errorf("%w: listen_port %d out of range 1..65535", ErrInvalidConfig, cfg.ListenPort)
	}
	switch cfg.PoolMode {
	case "custom", "shared", "pplns", "solo":
	default:
		return fmt.Errorf("%w: pool_mode %q must be custom, shared, pplns, or solo", ErrInvalidConfig, cfg.PoolMode)
	}
	switch cfg.Backend {
	case BackendStratumV1:
		if _, _, err := net.SplitHostPort(cfg.UpstreamPool); err != nil {
			return fmt.Errorf("%w: stratum_v1 requires upstream_pool as host:port: %v", ErrInvalidConfig, err)
		}
		if strings.TrimSpace(cfg.PoolWorker) == "" {
			return fmt.Errorf("%w: stratum_v1 requires a non-empty pool_worker", ErrInvalidConfig)
		}
		if cfg.StratumV1.MinShareDifficulty < 0 {
			return fmt.Errorf("%w: min_share_difficulty must be >= 0", ErrInvalidConfig)
		}
	case BackendStratumV2:
		if !strings.HasPrefix(cfg.StratumV2.EhashMintURL, "https://") && !strings.HasPrefix(cfg.StratumV2.EhashMintURL, "http://") {
			return fmt.Errorf("%w: stratum_v2 requires ehash_mint_url (http or https URL)", ErrInvalidConfig)
		}
		if strings.TrimSpace(cfg.StratumV2.Unit) == "" {
			return fmt.Errorf("%w: stratum_v2 requires a non-empty unit", ErrInvalidConfig)
		}
		if strings.TrimSpace(cfg.StratumV2.SidecarSocket) == "" {
			return fmt.Errorf("%w: stratum_v2 requires sidecar_socket", ErrInvalidConfig)
		}
		if strings.TrimSpace(cfg.StratumV2.CDKSocket) == "" {
			return fmt.Errorf("%w: stratum_v2 requires cdk_socket", ErrInvalidConfig)
		}
		if cfg.StratumV2.MaxSettlementSats == 0 || cfg.StratumV2.MaxDailySettlementSats == 0 || cfg.StratumV2.MaxFeeSats == 0 {
			return fmt.Errorf("%w: stratum_v2 requires non-zero max_settlement_sats, max_daily_settlement_sats, and max_fee_sats", ErrInvalidConfig)
		}
		if cfg.StratumV2.MaxSettlementSats > cfg.StratumV2.MaxDailySettlementSats {
			return fmt.Errorf("%w: max_settlement_sats cannot exceed max_daily_settlement_sats", ErrInvalidConfig)
		}
		if !cfg.StratumV2.StopOnUnknown {
			return fmt.Errorf("%w: stratum_v2 requires stop_on_unknown=true", ErrInvalidConfig)
		}
	}
	return nil
}

// NewBackend validates cfg and returns the selected backend. A disabled
// configuration returns a no-op backend so callers never branch on nil.
func NewBackend(cfg config_manager.MiningConfig, opts Options) (Backend, error) {
	cfg = NormalizeConfig(cfg)
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return &disabledBackend{}, nil
	}
	switch cfg.Backend {
	case BackendStratumV1:
		return newStratumV1Backend(cfg, opts), nil
	case BackendStratumV2:
		return newStratumV2Backend(cfg, opts), nil
	default:
		return nil, fmt.Errorf("%w: unknown backend %q", ErrInvalidConfig, cfg.Backend)
	}
}

type disabledBackend struct{}

func (*disabledBackend) Start(context.Context) error { return nil }
func (*disabledBackend) Stop() error                 { return nil }
func (*disabledBackend) Stats() Stats                { return Stats{} }

// StatsCounters is the lock-free counter block shared by both backends.
type statsCounters struct {
	connections    atomic.Int64
	submits        atomic.Int64
	accepted       atomic.Int64
	rejected       atomic.Int64
	credited       atomic.Int64
	invalid        atomic.Int64
	duplicate      atomic.Int64
	creditedBytes  atomic.Uint64
	creditedMillis atomic.Uint64
	ehashTokens    atomic.Int64
}

func (s *statsCounters) snapshot() Stats {
	return Stats{
		Connections:    s.connections.Load(),
		Submits:        s.submits.Load(),
		Accepted:       s.accepted.Load(),
		Rejected:       s.rejected.Load(),
		Credited:       s.credited.Load(),
		Invalid:        s.invalid.Load(),
		Duplicate:      s.duplicate.Load(),
		CreditedBytes:  s.creditedBytes.Load(),
		CreditedMillis: s.creditedMillis.Load(),
		EhashTokens:    s.ehashTokens.Load(),
	}
}

// DefaultMACResolver asks the kernel neighbor table for the MAC of a client IP.
// The NDS/OpenWrt host has `ip neigh`; a miss simply returns an error and the
// share is accepted by the pool but not credited.
func DefaultMACResolver(ip string) (string, error) {
	if strings.TrimSpace(ip) == "" {
		return "", errors.New("empty client IP")
	}
	out, err := exec.Command("ip", "neigh", "show", ip).Output()
	if err != nil {
		return "", fmt.Errorf("ip neigh show %s: %w", ip, err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] == "lladdr" {
				return CanonicalMAC(fields[i+1])
			}
		}
	}
	return "", fmt.Errorf("no neighbor MAC for %s", ip)
}

// CanonicalMAC validates and normalizes a MAC address to lower-case colon form.
func CanonicalMAC(raw string) (string, error) {
	hw, err := net.ParseMAC(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid MAC %q: %w", raw, err)
	}
	return strings.ToLower(hw.String()), nil
}

// resolveClientMAC prefers a MAC supplied by the sidecar, else resolves the
// client IP through the neighbor table.
func resolveClientMAC(resolver MACResolver, mac, ip string) string {
	if strings.TrimSpace(mac) != "" {
		if canonical, err := CanonicalMAC(mac); err == nil {
			return canonical
		}
	}
	if resolver == nil {
		resolver = DefaultMACResolver
	}
	if strings.TrimSpace(ip) == "" {
		return ""
	}
	canonical, err := resolver(ip)
	if err != nil {
		return ""
	}
	canonical, err = CanonicalMAC(canonical)
	if err != nil {
		return ""
	}
	return canonical
}

// closeOnce is a small helper for stopping connection loops exactly once.
type closeOnce struct {
	once sync.Once
	ch   chan struct{}
}

func newCloseOnce() *closeOnce {
	return &closeOnce{ch: make(chan struct{})}
}

func (c *closeOnce) close() {
	c.once.Do(func() { close(c.ch) })
}

func (c *closeOnce) closed() bool {
	select {
	case <-c.ch:
		return true
	default:
		return false
	}
}
