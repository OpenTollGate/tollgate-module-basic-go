package mining

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// SidecarProtocolVersion is sent in the first line of every stratum_v2
// sidecar connection. The sidecar is an external Stratum V2 / ehash
// translator paired with cdk-walletd; the Go process never links Rust/Noise.
const SidecarProtocolVersion = 1

// sidecarConfig is the handshake line sent to the external translator. It
// deliberately carries no pool password or mint secret: those stay in the
// trust root / OpenBao and are injected into the sidecar process environment.
type sidecarConfig struct {
	Type                   string `json:"type"`
	ProtocolVersion        int    `json:"protocol_version"`
	EhashMintURL           string `json:"ehash_mint_url"`
	MintKeysetID           string `json:"mint_keyset_id,omitempty"`
	Unit                   string `json:"unit"`
	PoolNoisePubkey        string `json:"pool_noise_pubkey,omitempty"`
	CDKSocket              string `json:"cdk_socket"`
	UpstreamPool           string `json:"upstream_pool,omitempty"`
	PoolWorker             string `json:"pool_worker,omitempty"`
	MaxSettlementSats      uint64 `json:"max_settlement_sats"`
	MaxDailySettlementSats uint64 `json:"max_daily_settlement_sats"`
	MaxFeeSats             uint64 `json:"max_fee_sats"`
	StopOnUnknown          bool   `json:"stop_on_unknown"`
}

// sidecarEvent is one newline-delimited JSON event from the sidecar.
type sidecarEvent struct {
	Type       string  `json:"type"`
	ClientMAC  string  `json:"client_mac,omitempty"`
	ClientIP   string  `json:"client_ip,omitempty"`
	Difficulty float64 `json:"difficulty,omitempty"`
	Accepted   bool    `json:"accepted,omitempty"`
	EhashToken string  `json:"ehash_token,omitempty"`
	Unit       string  `json:"unit,omitempty"`
	Error      string  `json:"error,omitempty"`
}

// StratumV2Backend connects to the external SV2/ehash translator sidecar over
// AF_UNIX, sends the shared config contract and turns its share events into
// local credits/token observations. The sidecar owns the Noise-encrypted SV2
// session, blinded ehash minting and cdk-walletd interaction.
type StratumV2Backend struct {
	cfg    config_manager.MiningConfig
	opts   Options
	ledger *Ledger
	stats  statsCounters

	mu      sync.Mutex
	conn    net.Conn
	stopped bool
	stop    *closeOnce
	wg      sync.WaitGroup
}

func newStratumV2Backend(cfg config_manager.MiningConfig, opts Options) *StratumV2Backend {
	return &StratumV2Backend{
		cfg:    cfg,
		opts:   opts,
		ledger: NewLedger(cfg.StratumV1, opts.Creditor),
		stop:   newCloseOnce(),
	}
}

// Start connects to the sidecar and sends the config handshake. It returns an
// error if the sidecar is not reachable, so the daemon can log the opt-in
// failure without affecting the base TollGate path.
func (b *StratumV2Backend) Start(ctx context.Context) error {
	conn, err := b.opts.dial()("unix", b.cfg.StratumV2.SidecarSocket)
	if err != nil {
		return fmt.Errorf("mining stratum_v2 connect sidecar %s: %w", b.cfg.StratumV2.SidecarSocket, err)
	}
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		conn.Close()
		return errors.New("mining stratum_v2 backend already stopped")
	}
	b.conn = conn
	b.mu.Unlock()

	handshake := sidecarConfig{
		Type:                   "config",
		ProtocolVersion:        SidecarProtocolVersion,
		EhashMintURL:           b.cfg.StratumV2.EhashMintURL,
		MintKeysetID:           b.cfg.StratumV2.MintKeysetID,
		Unit:                   b.cfg.StratumV2.Unit,
		PoolNoisePubkey:        b.cfg.StratumV2.PoolNoisePubkey,
		CDKSocket:              b.cfg.StratumV2.CDKSocket,
		UpstreamPool:           b.cfg.UpstreamPool,
		PoolWorker:             b.cfg.PoolWorker,
		MaxSettlementSats:      b.cfg.StratumV2.MaxSettlementSats,
		MaxDailySettlementSats: b.cfg.StratumV2.MaxDailySettlementSats,
		MaxFeeSats:             b.cfg.StratumV2.MaxFeeSats,
		StopOnUnknown:          b.cfg.StratumV2.StopOnUnknown,
	}
	line, err := json.Marshal(handshake)
	if err != nil {
		conn.Close()
		return fmt.Errorf("encode sidecar handshake: %w", err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		conn.Close()
		return fmt.Errorf("send sidecar handshake: %w", err)
	}

	b.wg.Add(1)
	go b.readLoop(conn)
	if ctx != nil {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			select {
			case <-ctx.Done():
				_ = b.Stop()
			case <-b.stop.ch:
			}
		}()
	}
	return nil
}

func (b *StratumV2Backend) readLoop(conn net.Conn) {
	defer b.wg.Done()
	defer conn.Close()
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev sidecarEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			log.Printf("mining stratum_v2 sidecar: malformed event: %v", err)
			continue
		}
		b.handleEvent(ev)
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) && !b.stop.closed() {
		log.Printf("mining stratum_v2 sidecar read: %v", err)
	}
}

func (b *StratumV2Backend) handleEvent(ev sidecarEvent) {
	switch ev.Type {
	case "share", "":
		b.stats.submits.Add(1)
		if !ev.Accepted {
			b.stats.rejected.Add(1)
			return
		}
		b.stats.accepted.Add(1)
		if ev.EhashToken != "" {
			b.stats.ehashTokens.Add(1)
			if b.opts.TokenSink != nil {
				mac := resolveClientMAC(b.opts.resolver(), ev.ClientMAC, ev.ClientIP)
				unit := ev.Unit
				if unit == "" {
					unit = b.cfg.StratumV2.Unit
				}
				if err := b.opts.TokenSink(mac, ev.EhashToken, unit); err != nil {
					log.Printf("mining stratum_v2 token sink: %v", err)
				}
			}
		}
		if ev.Difficulty < b.cfg.StratumV1.MinShareDifficulty {
			b.stats.invalid.Add(1)
			return
		}
		mac := resolveClientMAC(b.opts.resolver(), ev.ClientMAC, ev.ClientIP)
		if mac == "" {
			return
		}
		bytes, millis, credited, err := b.ledger.Apply(mac, ev.Difficulty)
		if err != nil {
			log.Printf("mining stratum_v2 credit %s: %v", mac, err)
			return
		}
		if credited {
			b.stats.credited.Add(1)
			b.stats.creditedBytes.Add(bytes)
			b.stats.creditedMillis.Add(millis)
		}
	case "error":
		log.Printf("mining stratum_v2 sidecar error: %s", ev.Error)
	case "status", "pong":
		// Informational heartbeats; no state change.
	default:
		// Forward-compatible: unknown event types are ignored.
	}
}

func (b *StratumV2Backend) Stop() error {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return nil
	}
	b.stopped = true
	conn := b.conn
	b.mu.Unlock()
	b.stop.close()
	if conn != nil {
		_ = conn.Close()
	}
	b.wg.Wait()
	return nil
}

func (b *StratumV2Backend) Stats() Stats { return b.stats.snapshot() }

// SidecarHandshakeForTest exposes the handshake shape without starting a
// socket (used by docs/contract tests).
func SidecarHandshakeForTest(cfg config_manager.MiningConfig) ([]byte, error) {
	cfg = NormalizeConfig(cfg)
	return json.Marshal(sidecarConfig{
		Type:                   "config",
		ProtocolVersion:        SidecarProtocolVersion,
		EhashMintURL:           cfg.StratumV2.EhashMintURL,
		MintKeysetID:           cfg.StratumV2.MintKeysetID,
		Unit:                   cfg.StratumV2.Unit,
		PoolNoisePubkey:        cfg.StratumV2.PoolNoisePubkey,
		CDKSocket:              cfg.StratumV2.CDKSocket,
		UpstreamPool:           cfg.UpstreamPool,
		PoolWorker:             cfg.PoolWorker,
		MaxSettlementSats:      cfg.StratumV2.MaxSettlementSats,
		MaxDailySettlementSats: cfg.StratumV2.MaxDailySettlementSats,
		MaxFeeSats:             cfg.StratumV2.MaxFeeSats,
		StopOnUnknown:          cfg.StratumV2.StopOnUnknown,
	})
}
