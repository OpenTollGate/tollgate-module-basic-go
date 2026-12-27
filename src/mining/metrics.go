package mining

import (
	"fmt"
	"net/http"
	"strings"
)

// PrometheusText renders the current backend Stats as privacy-safe Prometheus
// text. Labels are fixed only; no client MAC/IP, worker name, pool URL or
// per-user data is emitted.
func PrometheusText(s Stats) string {
	var b strings.Builder
	metric := func(name, help string, v int64) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n%s %d\n", name, help, name, name, v)
	}
	metric("tollgate_mining_connections", "Accepted mining backend connections", s.Connections)
	metric("tollgate_mining_submits", "Share submissions seen", s.Submits)
	metric("tollgate_mining_accepted", "Shares accepted by upstream/local validator", s.Accepted)
	metric("tollgate_mining_rejected", "Shares rejected", s.Rejected)
	metric("tollgate_mining_credited", "Accepted shares that granted credit", s.Credited)
	metric("tollgate_mining_invalid", "Invalid shares", s.Invalid)
	metric("tollgate_mining_duplicate", "Duplicate shares", s.Duplicate)
	metric("tollgate_mining_credited_bytes", "Bytes-equivalent credit granted", int64(s.CreditedBytes))
	metric("tollgate_mining_credited_millis", "Milliseconds-equivalent credit granted", int64(s.CreditedMillis))
	metric("tollgate_mining_ehash_tokens", "Native ehash tokens emitted", s.EhashTokens)
	// A tiny gauge for the currently enabled backend is intentionally absent:
	// the backend is a config fact, not a metric, and worker/client identity
	// must never become a label.
	return b.String()
}

// MetricsHandler serves /metrics from a Stats snapshot function. GET only.
func MetricsHandler(stats func() Stats) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(PrometheusText(stats())))
	})
}
