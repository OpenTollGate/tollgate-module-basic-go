package merchant

import (
	"errors"
	"fmt"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollwallet"
)

type quoteFailureConfigProvider struct{ cfg *config_manager.Config }

func (p *quoteFailureConfigProvider) GetConfig() *config_manager.Config { return p.cfg }

// quoteFailureWallet returns a mint-specific error from RequestMintQuote and a
// benign unpaid state from GetMintQuoteState so a success path's monitor cannot
// panic if exercised.
type quoteFailureWallet struct {
	tollwallet.WalletPort
	fail map[string]error
}

func (w *quoteFailureWallet) RequestMintQuote(amount uint64, mintURL string) (*tollwallet.MintQuote, error) {
	if err, ok := w.fail[tollwallet.NormalizeMintURL(mintURL)]; ok {
		return nil, err
	}
	return &tollwallet.MintQuote{
		QuoteID: "quote-ok",
		Request: "lnbc1ok",
		State:   tollwallet.StateUnpaid,
		Amount:  amount,
		Expiry:  9999999999,
	}, nil
}

func (w *quoteFailureWallet) GetMintQuoteState(quoteID string) (tollwallet.MintQuoteState, error) {
	return tollwallet.StateUnpaid, nil
}

func advertisedURLs(tracker *MintHealthTracker) map[string]bool {
	out := map[string]bool{}
	for _, m := range tracker.GetAdvertisedMintConfigs() {
		out[m.URL] = true
	}
	return out
}

func TestQuoteFailuresDemoteMintsFromAdvertisement(t *testing.T) {
	healthy := "http://mint.test/healthy"
	fail400 := "http://mint.test/fail400"
	fail429 := "http://mint.test/fail429"

	mintCfg := func(url string) config_manager.MintConfig {
		return config_manager.MintConfig{URL: url, PricePerStep: 1, PriceUnit: "sat", MinPurchaseSteps: 1}
	}
	cfg := &config_manager.Config{
		Metric:        "milliseconds",
		StepSize:      60000,
		AcceptedMints: []config_manager.MintConfig{mintCfg(healthy), mintCfg(fail400), mintCfg(fail429)},
	}
	tracker := NewMintHealthTracker(&quoteFailureConfigProvider{cfg: cfg})
	tracker.mu.Lock()
	for _, u := range []string{healthy, fail400, fail429} {
		tracker.reachableMints[u] = true
	}
	tracker.reachableCount = 3
	tracker.mu.Unlock()

	wallet := &quoteFailureWallet{fail: map[string]error{
		tollwallet.NormalizeMintURL(fail400): fmt.Errorf("HTTP 400: mint lightning backend unavailable"),
		tollwallet.NormalizeMintURL(fail429): fmt.Errorf("HTTP 429 Too Many Requests"),
	}}
	m := &Merchant{
		config:            cfg,
		tollwallet:        wallet,
		mintHealthTracker: tracker,
		lightningQuotes:   map[string]*lightningQuoteRecord{},
	}

	if got := advertisedURLs(tracker); len(got) != 3 {
		t.Fatalf("precondition: all three mint probes passed, advertised = %v", got)
	}

	// 400 from the mint's quote endpoint: structured mint failure + unreachable.
	if _, err := m.RequestLightningInvoice("aa:bb:cc:dd:ee:01", fail400, 1); !errors.Is(err, ErrMintInvoiceFailed) {
		t.Fatalf("400 quote failure error = %v, want ErrMintInvoiceFailed", err)
	}
	adv := advertisedURLs(tracker)
	if adv[fail400] {
		t.Fatalf("failing mint %s is still advertised: %v", fail400, adv)
	}
	if !adv[healthy] || !adv[fail429] {
		t.Fatalf("healthy/other mints lost after 400: %v", adv)
	}

	// 429 from the mint's quote endpoint: structured rate-limit + demoted from
	// advertisement, still reachable/registered.
	if _, err := m.RequestLightningInvoice("aa:bb:cc:dd:ee:02", fail429, 1); !errors.Is(err, ErrMintRateLimited) {
		t.Fatalf("429 quote failure error = %v, want ErrMintRateLimited", err)
	}
	adv = advertisedURLs(tracker)
	if adv[fail429] {
		t.Fatalf("rate-limited mint %s is still advertised: %v", fail429, adv)
	}
	if !adv[healthy] {
		t.Fatalf("healthy mint lost after 429: %v", adv)
	}
	if !tracker.IsReachable(fail429) {
		t.Fatalf("rate-limited mint must stay reachable/registered so stored e-cash stays usable")
	}

	// A successful quote re-admits the mint (stronger than a keysets probe).
	tracker.RecordQuoteSuccess(fail429)
	if adv = advertisedURLs(tracker); !adv[fail429] {
		t.Fatalf("mint %s was not re-admitted after successful quote: %v", fail429, adv)
	}
	tracker.RecordQuoteSuccess(fail400)
	if adv = advertisedURLs(tracker); !adv[fail400] {
		t.Fatalf("mint %s was not re-admitted after successful quote: %v", fail400, adv)
	}
}
