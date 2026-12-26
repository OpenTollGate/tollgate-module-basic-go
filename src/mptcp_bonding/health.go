package mptcp_bonding

import (
	"context"
	"encoding/json"
	"net"
	"os/exec"
	"strings"
	"time"
)

// Logger is the small logging surface the rehomer needs. The leaf module
// depends on nothing else, so the host adapts its logger to this interface.
type Logger interface {
	Infof(format string, args ...interface{})
	Warnf(format string, args ...interface{})
	Errorf(format string, args ...interface{})
}

type nopLogger struct{}

func (nopLogger) Infof(string, ...interface{})  {}
func (nopLogger) Warnf(string, ...interface{})  {}
func (nopLogger) Errorf(string, ...interface{}) {}

// DefaultLogger discards everything. Tests and callers that do not care use it.
func DefaultLogger() Logger { return nopLogger{} }

// Prober measures whether a peer is usable.
type Prober interface {
	Probe(ctx context.Context, peer Peer) Health
}

// TCPProber is the cheap default: it proves the endpoint accepts a TCP
// connection. It does NOT prove authentication or egress.
//
// The OMR lesson is explicit: a Shadowsocks server resets a wrong-key stream
// after the TCP handshake, so a port probe reports healthy while every flow
// fails. Use CommandProber when a real end-to-end check is available.
type TCPProber struct {
	Timeout time.Duration
}

func (p TCPProber) Probe(ctx context.Context, peer Peer) Health {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	d := net.Dialer{Timeout: timeout}
	start := time.Now()
	conn, err := d.DialContext(ctx, "tcp", peer.Endpoint)
	now := time.Now()
	if err != nil {
		return Health{Up: false, CheckedAt: now}
	}
	_ = conn.Close()
	return Health{
		Up:        true,
		RTTMs:     float64(now.Sub(start).Microseconds()) / 1000,
		CheckedAt: now,
	}
}

// CommandProber runs an operator-supplied shell command. Exit 0 means healthy.
//
// It may print a JSON object to override the default result:
//
//	{"up":true,"rtt_ms":23.4,"loss_pct":0}
//
// The peer is exposed as BOND_PEER_ID and BOND_PEER_ENDPOINT. A command that
// checks egress through the active tunnel is the recommended production probe;
// a plain TCP dial is not enough to catch an auth failure.
type CommandProber struct {
	Command string
	Timeout time.Duration
	Logger  Logger
}

func (p CommandProber) Probe(ctx context.Context, peer Peer) Health {
	if strings.TrimSpace(p.Command) == "" {
		return TCPProber{}.Probe(ctx, peer)
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "/bin/sh", "-c", p.Command)
	cmd.Env = append(cmd.Environ(),
		"BOND_PEER_ID="+peer.ID,
		"BOND_PEER_ENDPOINT="+peer.Endpoint,
	)
	out, err := cmd.Output()
	now := time.Now()
	if err != nil {
		return Health{Up: false, CheckedAt: now}
	}

	var parsed struct {
		Up      *bool    `json:"up"`
		RTTMs   *float64 `json:"rtt_ms"`
		LossPct *float64 `json:"loss_pct"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(string(out))), &parsed) == nil && parsed.Up != nil {
		h := Health{Up: *parsed.Up, CheckedAt: now}
		if parsed.RTTMs != nil {
			h.RTTMs = *parsed.RTTMs
		}
		if parsed.LossPct != nil {
			h.LossPct = *parsed.LossPct
		}
		return h
	}
	return Health{Up: true, CheckedAt: now}
}
