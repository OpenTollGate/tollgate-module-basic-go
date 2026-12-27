package mining

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrometheusTextAndHandlerExposeNoClientIdentity(t *testing.T) {
	stats := Stats{
		Connections: 2, Submits: 10, Accepted: 8, Rejected: 1, Credited: 7,
		Invalid: 1, Duplicate: 0, CreditedBytes: 700, CreditedMillis: 70, EhashTokens: 3,
	}
	text := PrometheusText(stats)
	for _, want := range []string{
		"tollgate_mining_connections 2",
		"tollgate_mining_submits 10",
		"tollgate_mining_accepted 8",
		"tollgate_mining_credited 7",
		"tollgate_mining_credited_bytes 700",
		"tollgate_mining_ehash_tokens 3",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	for _, bad := range []string{"mac", "worker", "pool", "192.168.", "{"} {
		if strings.Contains(text, bad) {
			t.Errorf("unexpected label/identity token %q in metrics:\n%s", bad, text)
		}
	}
	h := MetricsHandler(func() Stats { return stats })
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mining-metrics", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "tollgate_mining_accepted 8") {
		t.Fatalf("handler code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mining-metrics", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST code=%d", rec.Code)
	}
}
