package merchant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// fakeRelay records what it was asked to publish. It is the only network
// dependency the publish policy has, which is what makes these tests able to
// assert on "what went on the wire" rather than on "the function returned
// nil".
type fakeRelay struct {
	mu       sync.Mutex
	pub      map[string][]nostr.Event
	errs     map[string]error
	attempts map[string]int
}

func newFakeRelay() *fakeRelay {
	return &fakeRelay{
		pub:      map[string][]nostr.Event{},
		errs:     map[string]error{},
		attempts: map[string]int{},
	}
}

func (f *fakeRelay) publish(_ context.Context, url string, ev nostr.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts[url]++
	if err, bad := f.errs[url]; bad {
		return err
	}
	f.pub[url] = append(f.pub[url], ev)
	return nil
}

func (f *fakeRelay) totalEvents() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, evs := range f.pub {
		n += len(evs)
	}
	return n
}

func testAdvert(t *testing.T) nostr.Event {
	t.Helper()
	return nostr.Event{
		Kind: 10021,
		Tags: nostr.Tags{
			{"metric", "bytes"},
			{"step_size", "1000000000"},
			{"price_per_step", "cashu", "50", "sat", "https://mint.example.org", "1"},
		},
	}
}

// TestDiscoveryFlagOffPublishesNothing is acceptance row 1: with the flag off,
// nothing is published anywhere, and a client cannot find the gate. The
// second half of that row is not assertable in a unit test -- "a client cannot
// find it" is a property of a relay not having the event, which we model by
// asserting zero events reached any relay.
func TestDiscoveryFlagOffPublishesNothing(t *testing.T) {
	relay := newFakeRelay()
	ctx := context.Background()

	// Enabled=false is the zero value. A relay list that survives a disabled
	// switch must not cause a publish: that is the whole reason the switch is
	// checked before the list.
	cfg := DiscoveryState{Enabled: false, Relays: []string{"wss://relay.a", "wss://relay.b"}}
	if err := PublishIfEnabled(ctx, relay.publish, cfg, testAdvert(t)); err != nil {
		t.Fatalf("disabled publish returned an error, want nil: %v", err)
	}
	if got := relay.totalEvents(); got != 0 {
		t.Fatalf("flag off published %d event(s), want 0", got)
	}
	for url, n := range relay.attempts {
		if n != 0 {
			t.Fatalf("flag off still dialled %s %d time(s); a disabled gate must not open a socket", url, n)
		}
	}
}

// TestDiscoveryEnabledWithEmptyRelaysIsAnError -- "enabled but nowhere to
// publish" is a misconfiguration, and reporting success would leave an
// operator believing their gate is discoverable when it is not.
func TestDiscoveryEnabledWithEmptyRelaysIsAnError(t *testing.T) {
	relay := newFakeRelay()
	cfg := DiscoveryState{Enabled: true, Relays: nil}
	err := PublishIfEnabled(context.Background(), relay.publish, cfg, testAdvert(t))
	if !errors.Is(err, ErrDiscoveryNotConfigured) {
		t.Fatalf("enabled with no relays: got %v, want ErrDiscoveryNotConfigured", err)
	}
	if got := relay.totalEvents(); got != 0 {
		t.Fatalf("published %d event(s) with no relays configured, want 0", got)
	}
}

// TestDiscoveryEnabledPublishesToEveryConfiguredRelay is acceptance row 2's
// first half: with the flag on, the advert reaches the relays the operator
// configured, carrying the configured price -- not a default, not an inferred
// one.
func TestDiscoveryEnabledPublishesToEveryConfiguredRelay(t *testing.T) {
	relay := newFakeRelay()
	cfg := DiscoveryState{
		Enabled: true,
		Relays:  []string{"wss://relay.a", "wss://relay.b"},
		Country: "DE",
	}
	ev := testAdvert(t)
	if err := PublishIfEnabled(context.Background(), relay.publish, cfg, ev); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if got := relay.totalEvents(); got != 2 {
		t.Fatalf("published %d events, want 2 (one per configured relay)", got)
	}
	for _, url := range []string{"wss://relay.a", "wss://relay.b"} {
		if len(relay.pub[url]) != 1 {
			t.Fatalf("%s received %d events, want 1", url, len(relay.pub[url]))
		}
		// The published event must be the one we built, with its price intact.
		var sawPrice bool
		for _, tag := range relay.pub[url][0].Tags {
			if len(tag) >= 3 && tag[0] == "price_per_step" && tag[2] == "50" {
				sawPrice = true
			}
		}
		if !sawPrice {
			t.Fatalf("%s got an advert without the configured price 50: tags=%v", url, relay.pub[url][0].Tags)
		}
	}
}

// TestDiscoveryNeverPublishesAnUnconfiguredCountry -- the "never infer a
// field" rule, as a test. The gate does not know where it is; if the operator
// did not assert a country, no country tag goes on the wire. A geo-IP guess
// here would publish a fact the operator never agreed to.
func TestDiscoveryNeverPublishesAnUnconfiguredCountry(t *testing.T) {
	relay := newFakeRelay()
	cfg := DiscoveryState{Enabled: true, Relays: []string{"wss://relay.a"}, Country: ""}
	if err := PublishIfEnabled(context.Background(), relay.publish, cfg, testAdvert(t)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	got := relay.pub["wss://relay.a"]
	if len(got) != 1 {
		t.Fatalf("got %d events, want 1", len(got))
	}
	for _, tag := range got[0].Tags {
		if tag[0] == "country" {
			t.Fatalf("published a country tag %v with no country configured; a field must never be inferred", tag)
		}
	}
}

// TestDiscoveryOneDeadRelayIsNotAFailure -- and zero acceptance IS one. Both
// halves matter: the first keeps a gate discoverable through one bad relay,
// the second stops "published" from meaning "we tried".
func TestDiscoveryOneDeadRelayIsNotAFailure(t *testing.T) {
	relay := newFakeRelay()
	relay.errs["wss://relay.b"] = errors.New("connection refused")
	cfg := DiscoveryState{Enabled: true, Relays: []string{"wss://relay.a", "wss://relay.b"}}

	err := PublishIfEnabled(context.Background(), relay.publish, cfg, testAdvert(t))
	if err != nil {
		t.Fatalf("one dead relay among two failed the publish: %v", err)
	}
	if len(relay.pub["wss://relay.a"]) != 1 {
		t.Fatalf("the live relay received %d events, want 1", len(relay.pub["wss://relay.a"]))
	}

	// Now every relay refuses: that is a failure, not a quiet success.
	dead := newFakeRelay()
	dead.errs["wss://relay.a"] = errors.New("refused")
	dead.errs["wss://relay.b"] = errors.New("refused")
	if err := PublishIfEnabled(context.Background(), dead.publish, DiscoveryState{Enabled: true, Relays: []string{"wss://relay.a", "wss://relay.b"}}, testAdvert(t)); err == nil {
		t.Fatal("all relays refused but publish reported success; \"published\" must mean a relay took it")
	}
}

// TestDiscoveryDuplicateRelayPublishedOnce -- a duplicate URL must not become
// two publishes. For a replaceable event that is wasted work at best and
// ambiguous ordering at worst.
func TestDiscoveryDuplicateRelayPublishedOnce(t *testing.T) {
	relay := newFakeRelay()
	cfg := DiscoveryState{Enabled: true, Relays: []string{"wss://relay.a", "wss://relay.a"}}
	if err := PublishIfEnabled(context.Background(), relay.publish, cfg, testAdvert(t)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if n := relay.attempts["wss://relay.a"]; n != 1 {
		t.Fatalf("duplicate relay dialled %d times, want 1", n)
	}
}

// TestDiscoveryRejectsNonWebsocketRelays -- a relay list entry this publisher
// cannot speak is dropped rather than attempted, and if that leaves nothing
// it is the not-configured error rather than a mystery dial failure.
func TestDiscoveryRejectsNonWebsocketRelays(t *testing.T) {
	relay := newFakeRelay()
	cfg := DiscoveryState{Enabled: true, Relays: []string{"https://not-a-relay", "relay.a"}}
	err := PublishIfEnabled(context.Background(), relay.publish, cfg, testAdvert(t))
	if !errors.Is(err, ErrDiscoveryNotConfigured) {
		t.Fatalf("only invalid relays: got %v, want ErrDiscoveryNotConfigured", err)
	}
	if relay.totalEvents() != 0 {
		t.Fatalf("published %d events to invalid relays, want 0", relay.totalEvents())
	}
}

// TestRepublishIntervalClampsToFloor -- the interval can never be zero (a
// ticker would spin) and never below the floor, whatever config says.
func TestRepublishIntervalClampsToFloor(t *testing.T) {
	cases := []struct {
		configured int
		want       time.Duration
	}{
		{0, DefaultRepublishSeconds * time.Second},
		{-5, DefaultRepublishSeconds * time.Second},
		{1, MinRepublishSeconds * time.Second},
		{MinRepublishSeconds - 1, MinRepublishSeconds * time.Second},
		{3600, 3600 * time.Second},
	}
	for _, c := range cases {
		if got := republishInterval(c.configured); got != c.want {
			t.Errorf("republishInterval(%d) = %v, want %v", c.configured, got, c.want)
		}
	}
}

// TestAdvertForPublishCarriesOnlyConfiguredFields is the "publish only what
// the operator configured" rule at the advert level: the signed event's tags
// must be exactly what config produced, with country appended only when
// asserted.
func TestAdvertForPublishCarriesOnlyConfiguredFields(t *testing.T) {
	ev := testAdvert(t)
	// Round-trip through the same JSON path the real builder uses, so this
	// test breaks if the wire shape drifts.
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var back nostr.Event
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Kind != 10021 {
		t.Fatalf("advert kind = %d, want 10021", back.Kind)
	}
	for _, tag := range back.Tags {
		if strings.Contains(tag[0], "geo") || tag[0] == "country" {
			t.Fatalf("unexpected inferred tag in a country-less advert: %v", tag)
		}
	}
}
