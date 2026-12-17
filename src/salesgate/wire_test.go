package salesgate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

func signedAdvertJSON(t *testing.T) string {
	t.Helper()
	return signedAdvert(t).String()
}

// The wiring must produce a gate that closes for real: an advertisement actually
// leaves the relay on a refusing decision, and the switch a handler would ask is
// closed.
func TestBuildProducesAGateThatActuallyWithdraws(t *testing.T) {
	relay := newFakeRelay(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	w, err := Build(ctx, MerchantWiring{
		Advertisement: func() string { return signedAdvertJSON(t) },
		Relays:        []string{relay.url()},
		SigningKey:    testSK,
		Policy:        stubPolicy{d: Decision{Sell: false, State: "down", Reason: "path down"}},
		Pool:          nostr.NewSimplePool(context.Background()),
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	out := w.Gate.Evaluate(ctx)
	if out.Sell {
		t.Fatal("wired gate sold with a refusing policy")
	}
	if _, ok := w.Payments.Allow(); ok {
		t.Fatal("the switch a handler asks is open")
	}
	if err := w.Payments.AcceptToken(); !errors.Is(err, ErrPurchaseRefused) {
		t.Fatalf("handler was not refused: %v", err)
	}
}

// The reverse: a permitting policy opens the switch AND the offer reaches the relay.
func TestBuildPublishesWhenSelling(t *testing.T) {
	relay := newFakeRelay(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	advert := signedAdvert(t)
	w, err := Build(ctx, MerchantWiring{
		Advertisement: func() string { return advert.String() },
		Relays:        []string{relay.url()},
		SigningKey:    testSK,
		Policy:        stubPolicy{d: Decision{Sell: true, State: "up", Reason: "carrying"}},
		Pool:          nostr.NewSimplePool(context.Background()),
	})
	if err != nil {
		t.Fatal(err)
	}
	out := w.Gate.Evaluate(ctx)
	if !out.Sell || !out.AdvertPublished {
		t.Fatalf("permitting policy did not open and publish: %+v", out)
	}
	if _, ok := w.Payments.Allow(); !ok {
		t.Fatal("switch stayed closed while selling")
	}
	if !relay.has(advert.ID) {
		t.Fatal("the advertisement never reached the relay")
	}
}

// The builder must ask the merchant every time, not capture one string: the
// advertised mint set changes as mints go unhealthy, and republishing a stale capture
// advertises a mint that can no longer serve a purchase.
//
// The test drives a full close/reopen cycle, because "at least one call" is satisfied
// by a capture taken at construction time — which is exactly the bug.
func TestBuilderAsksTheMerchantEachTime(t *testing.T) {
	relay := newFakeRelay(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	calls := 0
	permit := true
	w, err := Build(ctx, MerchantWiring{
		Advertisement: func() string {
			calls++
			return signedAdvertJSON(t)
		},
		Relays:     []string{relay.url()},
		SigningKey: testSK,
		Policy:     policyFunc(func() Decision { return Decision{Sell: permit, State: "up"} }),
		Pool:       nostr.NewSimplePool(context.Background()),
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Gate.Evaluate(ctx) // open + publish
	first := calls

	// Close: the offer must be withdrawn.
	permit = false
	w.Gate.Evaluate(ctx)

	// Reopen: this must build a FRESH advertisement, not reuse the captured one.
	permit = true
	w.Gate.Evaluate(ctx)
	if calls <= first {
		t.Fatalf("the merchant was asked %d time(s) across a close and reopen; a captured advertisement was reused", calls)
	}
}

// policyFunc is a Policy whose answer can change between evaluations.
type policyFunc func() Decision

func (f policyFunc) AllowSale(context.Context) (Decision, error) { return f(), nil }

// Every missing piece is an error, because each one would produce a gate that looks
// wired and closes nothing.
func TestBuildRefusesIncompleteWiring(t *testing.T) {
	pool := nostr.NewSimplePool(context.Background())
	base := MerchantWiring{
		Advertisement: func() string { return signedAdvertJSON(t) },
		Relays:        []string{"ws://127.0.0.1:1"},
		SigningKey:    testSK,
		Policy:        stubPolicy{},
		Pool:          pool,
	}

	cases := map[string]func(*MerchantWiring){
		"no policy":        func(w *MerchantWiring) { w.Policy = nil },
		"no advert source": func(w *MerchantWiring) { w.Advertisement = nil },
		"no relays":        func(w *MerchantWiring) { w.Relays = nil },
		"no signing key":   func(w *MerchantWiring) { w.SigningKey = "" },
		"no pool":          func(w *MerchantWiring) { w.Pool = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			w := base
			mutate(&w)
			if _, err := Build(context.Background(), w); err == nil {
				t.Fatal("incomplete wiring was accepted")
			}
		})
	}
}

// An empty advertisement is a merchant failure, not an empty offer worth publishing.
func TestBuildFailsWhenTheMerchantHasNoAdvertisement(t *testing.T) {
	relay := newFakeRelay(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	w, err := Build(ctx, MerchantWiring{
		Advertisement: func() string { return "" },
		Relays:        []string{relay.url()},
		SigningKey:    testSK,
		Policy:        stubPolicy{d: Decision{Sell: true, State: "up"}},
		Pool:          nostr.NewSimplePool(context.Background()),
	})
	if err != nil {
		t.Fatalf("Build should succeed and fail at publish time: %v", err)
	}
	out := w.Gate.Evaluate(ctx)
	if out.AdvertPublished {
		t.Fatal("published an empty advertisement")
	}
	if len(relay.byID) != 0 {
		t.Fatalf("%d event(s) reached the relay from an empty advertisement", len(relay.byID))
	}
}

// The honesty list must name the unwired parts. If someone gates the handler, the
// first entry must disappear — otherwise this function is decoration.
func TestUnwiredNamesWhatIsActuallyUnwired(t *testing.T) {
	gated := Unwired(true)
	for _, s := range gated {
		if contains(s, "no purchase handler calls") {
			t.Fatal("a gated merchant still reports an ungated handler")
		}
	}
	ungated := Unwired(false)
	found := false
	for _, s := range ungated {
		if contains(s, "no purchase handler calls") {
			found = true
		}
	}
	if !found {
		t.Fatal("an ungated merchant does not report the ungated handler")
	}
	if len(ungated) <= len(gated) {
		t.Fatal("gating did not reduce the unwired list")
	}
}

func contains(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && indexOfStr(haystack, needle) >= 0
}

func indexOfStr(h, n string) int {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return i
		}
	}
	return -1
}
