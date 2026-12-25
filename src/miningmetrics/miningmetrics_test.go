package miningmetrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTextAndHandlerExposeFixedLabelsOnly(t *testing.T) {
	var m Metrics
	m.SharesValid.Add(3)
	m.SharesInvalid.Add(1)
	m.CreditsGranted.Add(2)
	m.CreditedBytes.Add(4096)
	m.EhashMinted.Add(7)
	m.SetBackendConnections("stratum_v1", 2)
	m.SetBackendConnections("stratum_v2", 1)
	m.SetBackendConnections("evil/user=mac", 99) // ignored: not a fixed enum

	text := m.Text()
	for _, want := range []string{
		"tollgate_mining_shares_valid 3",
		"tollgate_mining_shares_invalid 1",
		"tollgate_mining_credits_granted 2",
		"tollgate_mining_ehash_minted 7",
		`tollgate_mining_backend_connections{backend="stratum_v1"} 2`,
		`tollgate_mining_backend_connections{backend="stratum_v2"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "evil") || strings.Contains(text, "mac=") || strings.Contains(text, "worker") {
		t.Errorf("unexpected/user label in metrics:\n%s", text)
	}
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "tollgate_mining_shares_valid 3") {
		t.Fatalf("handler code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST code = %d", rec.Code)
	}
}
