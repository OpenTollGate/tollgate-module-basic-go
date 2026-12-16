package merchant

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollwallet"
)

const coinosLikeInfo = `{"name":"Coinos","nuts":{"4":{"methods":[],"disabled":true},"5":{"methods":[],"disabled":true},"7":{"supported":true}}}`

const healthyInfo = `{"name":"Healthy","nuts":{"4":{"methods":[{"method":"bolt11","unit":"sat"}],"disabled":false},"5":{"methods":[{"method":"bolt11","unit":"sat"}],"disabled":false}}}`

func TestClosingReasonFromInfo(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"coinos-like disabled NUT-04/05", coinosLikeInfo, "closing"},
		{"healthy methods present", healthyInfo, ""},
		{"html parked page ignored", "<!doctype html><html>parked</html>", ""},
		{"missing nuts ignored", `{"name":"x"}`, ""},
		{"empty NUT-04 methods only", `{"nuts":{"4":{"methods":[]}}}`, "NUT-04"},
		{"withdrawals disabled only", `{"nuts":{"4":{"methods":[{"method":"bolt11"}]},"5":{"methods":[],"disabled":true}}}`, "NUT-05"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := closingReasonFromInfo([]byte(tc.body))
			if tc.want == "" && got != "" {
				t.Errorf("got closing reason %q, want none", got)
			}
			if tc.want != "" && !containsFold(got, tc.want) {
				t.Errorf("got closing reason %q, want substring %q", got, tc.want)
			}
		})
	}
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func TestInitialProbeDetectsClosingAndStaysSticky(t *testing.T) {
	var healthy atomic.Bool
	closingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			if healthy.Load() {
				_, _ = w.Write([]byte(healthyInfo))
			} else {
				_, _ = w.Write([]byte(coinosLikeInfo))
			}
		case "/v1/keysets":
			writeKeysetsOK(w)
		default:
			http.NotFound(w, r)
		}
	}))
	defer closingSrv.Close()

	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			_, _ = w.Write([]byte(healthyInfo))
		case "/v1/keysets":
			writeKeysetsOK(w)
		default:
			http.NotFound(w, r)
		}
	}))
	defer healthySrv.Close()

	cfg := mintConfigWithURLs(closingSrv.URL, healthySrv.URL)
	tracker := newTestTracker(cfg, nil)
	tracker.RunInitialProbe()

	isClosing, reason := tracker.IsClosing(closingSrv.URL)
	if !isClosing || reason == "" {
		t.Fatalf("closing mint not classified: closing=%v reason=%q", isClosing, reason)
	}
	if tracker.IsReachable(closingSrv.URL) {
		t.Fatal("closing mint must not be reachable/advertised")
	}
	if !tracker.IsReachable(healthySrv.URL) {
		t.Fatal("healthy mint should remain reachable")
	}
	adv := tracker.GetAdvertisedMintConfigs()
	if len(adv) != 1 || adv[0].URL != healthySrv.URL {
		t.Fatalf("advertised = %+v, want only healthy mint", adv)
	}
	if closing := tracker.GetClosingMints(); closing[closingSrv.URL] == "" {
		t.Fatalf("GetClosingMints missing closing mint: %+v", closing)
	}

	// Later keysets probes and even a successful quote record must NOT re-admit
	// a closing mint (sticky).
	tracker.RecordQuoteSuccess(closingSrv.URL)
	tracker.RunProactiveCheck()
	if tracker.IsReachable(closingSrv.URL) {
		t.Fatal("closing mint became reachable again after proactive check")
	}
	for _, m := range tracker.GetAdvertisedMintConfigs() {
		if m.URL == closingSrv.URL {
			t.Fatalf("closing mint reappeared in advertisement: %+v", tracker.GetAdvertisedMintConfigs())
		}
	}

	// Explicit operator override clears sticky state; once the mint is healthy
	// again the next probe may re-admit it.
	tracker.ClearClosingMint(closingSrv.URL)
	healthy.Store(true)
	tracker.RunProactiveCheck()
	tracker.RunProactiveCheck()
	tracker.RunProactiveCheck()
	if !tracker.IsReachable(closingSrv.URL) {
		t.Fatalf("mint was not re-admitted after operator clear + healthy probes")
	}
	if adv := tracker.GetAdvertisedMintConfigs(); len(adv) != 2 {
		t.Fatalf("advertised after override = %+v, want both mints", adv)
	}
}

func TestClosingQuoteErrorIsStructuredAndDemotesSticky(t *testing.T) {
	srvHealthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			_, _ = w.Write([]byte(healthyInfo))
		case "/v1/keysets":
			writeKeysetsOK(w)
		}
	}))
	defer srvHealthy.Close()
	srvClosing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			// Not closing via metadata: force classification through the quote
			// refusal path (e.g. mint announces closure only in error text).
			_, _ = w.Write([]byte(healthyInfo))
		case "/v1/keysets":
			writeKeysetsOK(w)
		}
	}))
	defer srvClosing.Close()

	cfg := mintConfigWithURLs(srvHealthy.URL, srvClosing.URL)
	cfg.Metric = "milliseconds"
	cfg.StepSize = 60000
	tracker := newTestTracker(cfg, nil)
	tracker.RunInitialProbe()
	if adv := tracker.GetAdvertisedMintConfigs(); len(adv) != 2 {
		t.Fatalf("precondition advertised = %+v, want 2", adv)
	}

	wallet := &quoteFailureWallet{fail: map[string]error{
		tollwallet.NormalizeMintURL(srvClosing.URL): fmt.Errorf("mint failed to create invoice: https://mint.coinos.io/: This mint is closing. Deposits and Lightning withdrawals are off. To cash out, contact support@coinos.io"),
	}}
	m := &Merchant{
		config:            cfg,
		tollwallet:        wallet,
		mintHealthTracker: tracker,
		lightningQuotes:   map[string]*lightningQuoteRecord{},
	}
	_, err := m.RequestLightningInvoice("aa:bb:cc:dd:ee:01", srvClosing.URL, 1)
	if !errors.Is(err, ErrMintClosing) {
		t.Fatalf("error = %v, want ErrMintClosing", err)
	}
	if isClosing, reason := tracker.IsClosing(srvClosing.URL); !isClosing || !containsFold(reason, "closing") {
		t.Fatalf("mint not sticky closing after quote refusal: closing=%v reason=%q", isClosing, reason)
	}
	for _, mint := range tracker.GetAdvertisedMintConfigs() {
		if mint.URL == srvClosing.URL {
			t.Fatalf("closing mint still advertised: %+v", tracker.GetAdvertisedMintConfigs())
		}
	}
	if len(tracker.GetReachableMintConfigs()) != 1 {
		t.Fatalf("reachable = %+v, want only healthy mint", tracker.GetReachableMintConfigs())
	}
	// A late success does not clear closing (sticky until operator override).
	tracker.RecordQuoteSuccess(srvClosing.URL)
	if ok, _ := tracker.IsClosing(srvClosing.URL); !ok {
		t.Fatal("RecordQuoteSuccess wrongly cleared closing state")
	}

	// Local quote-table refusals must never classify a mint as closing.
	localErr := fmt.Errorf("%w: too many", ErrTooManyQuotes)
	if isMintClosingError(localErr) {
		t.Fatal("local quote-table refusal misclassified as closing")
	}
}

func TestClosingMintsPersistAcrossTrackerRestart(t *testing.T) {
	const mintClosing = "http://closing.test"
	const mintLate = "http://late.test"
	dir := t.TempDir()
	statePath := filepath.Join(dir, "closing-mints.json")
	cfg := mintConfigWithURLs(mintClosing, mintLate)
	cfg.AcceptedMints[0].URL = mintClosing
	cfg.AcceptedMints[1].URL = mintLate

	tr1 := NewMintHealthTracker(&mockConfigProvider{config: cfg})
	tr1.SetClosingMintsPath(statePath)
	tr1.RecordQuoteClosing(mintClosing, "mint is closing: NUT-05 disabled")
	tr1.RecordQuoteClosing(mintLate, "This mint is closing. Deposits and Lightning withdrawals are off.")

	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("closing state file not written: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("closing state file mode=%o want 600", perm)
	}

	// Simulated restart: healthy /v1/info + keysets server must not re-admit a
	// quote-refusal-closed mint (late.test has a healthy /v1/info in production).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"nuts":{"4":{"methods":[{"method":"bolt11","unit":"sat"}],"disabled":false},"5":{"methods":[{"method":"bolt11","unit":"sat"}],"disabled":false}}}`))
			return
		}
		writeKeysetsOK(w)
	}))
	defer srv.Close()
	cfg.AcceptedMints[0].URL = srv.URL
	cfg.AcceptedMints[1].URL = srv.URL + "/late"
	statePath2 := filepath.Join(dir, "closing-mints-2.json")
	// Persist the two URLs that match the probe server, then reload.
	tr1b := NewMintHealthTracker(&mockConfigProvider{config: cfg})
	tr1b.SetClosingMintsPath(statePath2)
	tr1b.RecordQuoteClosing(cfg.AcceptedMints[0].URL, "closing A")
	tr1b.RecordQuoteClosing(cfg.AcceptedMints[1].URL, "closing B")

	tr2 := NewMintHealthTracker(&mockConfigProvider{config: cfg})
	tr2.SetClosingMintsPath(statePath2)
	if ok, _ := tr2.IsClosing(cfg.AcceptedMints[0].URL); !ok {
		t.Fatal("restored tracker lost closing state for first mint")
	}
	if ok, _ := tr2.IsClosing(cfg.AcceptedMints[1].URL); !ok {
		t.Fatal("restored tracker lost closing state for late-refusal mint")
	}
	tr2.RunInitialProbe()
	if got := tr2.GetAdvertisedMintConfigs(); len(got) != 0 {
		t.Fatalf("persisted closing mints were re-admitted after restart: %+v", got)
	}
	// Explicit operator override clears and persists the removal.
	tr2.ClearClosingMint(cfg.AcceptedMints[1].URL)
	if ok, _ := tr2.IsClosing(cfg.AcceptedMints[1].URL); ok {
		t.Fatal("ClearClosingMint did not clear state")
	}

	tr3 := NewMintHealthTracker(&mockConfigProvider{config: cfg})
	tr3.SetClosingMintsPath(statePath2)
	if ok, _ := tr3.IsClosing(cfg.AcceptedMints[0].URL); !ok {
		t.Fatal("first mint should still be closing after restart")
	}
	if ok, _ := tr3.IsClosing(cfg.AcceptedMints[1].URL); ok {
		t.Fatal("cleared mint reappeared as closing after restart")
	}
}
