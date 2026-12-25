package stealthssid

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateMode(t *testing.T) {
	for _, ok := range []string{"", "branded", "blend", "custom", " BLEND "} {
		if err := ValidateMode(ok); err != nil {
			t.Errorf("ValidateMode(%q): %v", ok, err)
		}
	}
	if err := ValidateMode("neighbour-copy"); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestValidateGuestSSID(t *testing.T) {
	cases := []struct {
		ssid, private string
		wantErr       bool
	}{
		{"WLAN-7F3A", "Private-c08r4d0r-OQ3Q", false},
		{"HomeNet-4C2B", "", false},
		{"", "", true},
		{" WLAN-7F3A", "", true},
		{"TollGate-1234", "", true},
		{"!Archipelago-1234", "", true},
		{"Private-other", "", true},
		{"Private-c08r4d0r-OQ3Q", "Private-c08r4d0r-OQ3Q", true},
		{strings.Repeat("a", 33), "", true},
		{"bad\nname", "", true},
	}
	for _, tc := range cases {
		err := ValidateGuestSSID(tc.ssid, tc.private)
		if (err != nil) != tc.wantErr {
			t.Errorf("ValidateGuestSSID(%q, %q) err=%v wantErr=%v", tc.ssid, tc.private, err, tc.wantErr)
		}
	}
}

func TestGenerateOfflineNoNeighbourOrBrandCopy(t *testing.T) {
	r := bytes.NewReader([]byte{0x7f, 0x3a, 0x00, 0x01, 0x00, 0x02, 0x00, 0x03, 0x00, 0x04})
	got, err := GenerateOffline(3, r, []string{"WLAN-7F3A", "Private-c08r4d0r-OQ3Q"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 suggestions, got %d", len(got))
	}
	seen := map[string]bool{}
	for _, s := range got {
		if s.Source != "offline" || s.Selected {
			t.Errorf("suggestion must be unselected offline: %+v", s)
		}
		if seen[s.SSID] {
			t.Errorf("duplicate suggestion %q", s.SSID)
		}
		seen[s.SSID] = true
		if s.SSID == "WLAN-7F3A" {
			t.Error("copied forbidden neighbour SSID")
		}
		if IsBrandLike(s.SSID) || IsPrivateLike(s.SSID) {
			t.Errorf("unsafe suggestion %q", s.SSID)
		}
	}
}

func TestRejectObservedCopy(t *testing.T) {
	if err := RejectObservedCopy("HomeNet-4C2B", []string{"homenet-4c2b"}); err == nil {
		t.Fatal("exact observed copy accepted")
	}
	if err := RejectObservedCopy("WLAN-0001", []string{"HomeNet-4C2B"}); err != nil {
		t.Fatal(err)
	}
}

func TestRoutstrSuggestRequiresConfirmationBalanceAndCap(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("auth = %q", got)
		}
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "neighbour") || strings.Contains(string(raw), "192.168.") {
			t.Errorf("sensitive data sent in prompt: %s", raw)
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{"message": map[string]string{"content": "WLAN-8A2F\nHomeNet-4C2B\nTollGate-BAD\nWLAN-8A2F"}}},
		})
	}))
	defer srv.Close()

	balance := uint64(100)
	c := &RoutstrConfig{
		Endpoint:  srv.URL,
		Model:     "test-model",
		APIKey:    "test-key",
		MaxSats:   25,
		CachePath: filepath.Join(t.TempDir(), "cache.json"),
		Balance:   func(context.Context) (uint64, error) { return balance, nil },
	}
	ctx := context.Background()
	req := RoutstrRequest{Count: 2, ConfirmedSpend: false, MaxSats: 20}
	if _, err := c.Suggest(ctx, req); err != ErrSpendNotConfirmed {
		t.Fatalf("unconfirmed err = %v", err)
	}
	if calls != 0 {
		t.Fatal("unconfirmed request hit the network")
	}
	req.ConfirmedSpend = true
	req.MaxSats = 30
	if _, err := c.Suggest(ctx, req); err != ErrCapExceeded {
		t.Fatalf("over-cap err = %v", err)
	}
	req.MaxSats = 20
	balance = 5
	if _, err := c.Suggest(ctx, req); err == nil || !strings.Contains(err.Error(), "insufficient") {
		t.Fatalf("low-balance err = %v", err)
	}
	balance = 100
	req.Forbidden = []string{"HomeNet-4C2B"}
	res, err := c.Suggest(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if len(res.Suggestions) != 1 || res.Suggestions[0].SSID != "WLAN-8A2F" {
		t.Fatalf("suggestions = %+v", res.Suggestions)
	}
	if res.Cached || res.CostSats != 20 {
		t.Fatalf("result = %+v", res)
	}
	// Second call uses the cache: no second network charge.
	res2, err := c.Suggest(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !res2.Cached || res2.CostSats != 0 {
		t.Fatalf("cache miss: calls=%d result=%+v", calls, res2)
	}
	// TTL expiry forces a fresh explicit request.
	c.Now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	if _, err := c.Suggest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("expired cache reused: calls=%d", calls)
	}
}

func TestRoutstrCacheExpiredAndUnknownBalanceFailClosed(t *testing.T) {
	c := &RoutstrConfig{Endpoint: "http://example.invalid", Model: "m", MaxSats: 10, CachePath: filepath.Join(t.TempDir(), "c.json")}
	_, err := c.Suggest(context.Background(), RoutstrRequest{ConfirmedSpend: true})
	if err == nil || !strings.Contains(err.Error(), "balance") {
		t.Fatalf("missing balance checker err = %v", err)
	}
}
