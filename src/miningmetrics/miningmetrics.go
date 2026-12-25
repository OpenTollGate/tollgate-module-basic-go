// Package miningmetrics is a lightweight, privacy-safe Prometheus exposition
// surface for the optional mining/ehash role. Labels are deliberately limited
// to fixed enums (backend, reason); client MAC/IP/worker names are never labels.
package miningmetrics

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Metrics is safe for concurrent use. Zero value is ready.
type Metrics struct {
	SharesValid        atomic.Uint64
	SharesInvalid      atomic.Uint64
	SharesAccepted     atomic.Uint64
	CreditsGranted     atomic.Uint64
	CreditedBytes      atomic.Uint64
	CreditedMillis     atomic.Uint64
	PreauthAllows      atomic.Uint64
	PreauthDenies      atomic.Uint64
	SV2Connections     atomic.Uint64
	SV2Frames          atomic.Uint64
	SV2Errors          atomic.Uint64
	EhashMinted        atomic.Uint64
	UptimeSeconds      atomic.Uint64
	mu                 sync.RWMutex
	backendConnections map[string]uint64 // backend enum: stratum_v1 | stratum_v2
}

// SetBackendConnections sets the gauge for a fixed backend label.
func (m *Metrics) SetBackendConnections(backend string, n uint64) {
	switch backend {
	case "stratum_v1", "stratum_v2":
	default:
		return
	}
	m.mu.Lock()
	if m.backendConnections == nil {
		m.backendConnections = map[string]uint64{}
	}
	m.backendConnections[backend] = n
	m.mu.Unlock()
}

func counter(name, help string, v uint64) string {
	return fmt.Sprintf("# HELP %s %s\n# TYPE %s counter\n%s %d\n", name, help, name, name, v)
}

// Text renders Prometheus text exposition format (version 0.0.4).
func (m *Metrics) Text() string {
	var b strings.Builder
	b.WriteString("# HELP tollgate_mining_shares_valid Valid shares accepted for credit\n# TYPE tollgate_mining_shares_valid counter\ntollgate_mining_shares_valid ")
	fmt.Fprintf(&b, "%d\n", m.SharesValid.Load())
	b.WriteString(counter("tollgate_mining_shares_invalid", "Invalid/rejected shares", m.SharesInvalid.Load()))
	b.WriteString(counter("tollgate_mining_shares_accepted", "Shares accepted by upstream", m.SharesAccepted.Load()))
	b.WriteString(counter("tollgate_mining_credits_granted", "Session credits granted from mining", m.CreditsGranted.Load()))
	b.WriteString(counter("tollgate_mining_credited_bytes", "Bytes-equivalent credited", m.CreditedBytes.Load()))
	b.WriteString(counter("tollgate_mining_credited_millis", "Milliseconds-equivalent credited", m.CreditedMillis.Load()))
	b.WriteString(counter("tollgate_mining_preauth_allows", "Pre-auth Stratum allows evaluated", m.PreauthAllows.Load()))
	b.WriteString(counter("tollgate_mining_preauth_denies", "Pre-auth Stratum denies evaluated", m.PreauthDenies.Load()))
	b.WriteString(counter("tollgate_mining_sv2_connections", "SV2 sidecar connections", m.SV2Connections.Load()))
	b.WriteString(counter("tollgate_mining_sv2_frames", "SV2 frames processed", m.SV2Frames.Load()))
	b.WriteString(counter("tollgate_mining_sv2_errors", "SV2 errors", m.SV2Errors.Load()))
	b.WriteString(counter("tollgate_mining_ehash_minted", "Native ehash tokens minted", m.EhashMinted.Load()))
	b.WriteString(counter("tollgate_mining_uptime_seconds", "Mining subsystem uptime seconds", m.UptimeSeconds.Load()))

	b.WriteString("# HELP tollgate_mining_backend_connections Open mining backend connections by fixed backend enum\n# TYPE tollgate_mining_backend_connections gauge\n")
	m.mu.RLock()
	keys := make([]string, 0, len(m.backendConnections))
	for k := range m.backendConnections {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "tollgate_mining_backend_connections{backend=%q} %d\n", k, m.backendConnections[k])
	}
	m.mu.RUnlock()
	return b.String()
}

// Handler returns an http.Handler for /metrics.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(m.Text()))
	})
}
