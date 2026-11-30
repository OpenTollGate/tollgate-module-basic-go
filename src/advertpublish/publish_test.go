package advertpublish

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// signedAdvert is a well-formed advertisement: kind 10021, tags, and a signature.
// checkEvent only requires a non-empty Sig, because the caller has already signed
// with the merchant's key and re-verifying here would duplicate merchant.go.
func signedAdvert() nostr.Event {
	return nostr.Event{
		Kind:    Kind,
		Tags:    nostr.Tags{{"metric", "milliseconds"}, {"step_size", "60000"}, {"tips", "1", "2"}},
		Content: "",
		Sig:     "00",
	}
}

// recorder is a Publisher that remembers what it was asked to send.
type recorder struct {
	mu      sync.Mutex
	sent    []nostr.Event
	relays  [][]string
	result  Result
	err     error
	callCnt int
}

func (r *recorder) Publish(_ context.Context, relays []string, evt nostr.Event) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.callCnt++
	r.sent = append(r.sent, evt)
	r.relays = append(r.relays, relays)
	return r.result, r.err
}

func TestConfigZeroValueIsOff(t *testing.T) {
	var c Config
	if c.Enabled {
		t.Fatal("the zero Config must be off; an advertisement discloses location and price")
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("a disabled config must validate: %v", err)
	}
}

func TestValidateRefusesEnabledWithNoRelays(t *testing.T) {
	c := Config{Enabled: true}
	if err := c.Validate(); err == nil {
		t.Fatal("enabled with no relays must be a configuration error, not a silent no-op")
	}
}

func TestValidateRefusesEmptyRelay(t *testing.T) {
	c := Config{Enabled: true, Relays: []string{"wss://ok.example", ""}}
	if err := c.Validate(); err == nil {
		t.Fatal("an empty relay URL must be refused")
	}
}

func TestIntervalDefaults(t *testing.T) {
	if got := (Config{}).Interval(); got != DefaultRepublish {
		t.Fatalf("Interval() = %v, want %v", got, DefaultRepublish)
	}
	if got := (Config{Republish: time.Minute}).Interval(); got != time.Minute {
		t.Fatalf("Interval() = %v, want 1m", got)
	}
}

func TestCheckEventRefusesAnAdvertisementThatClaimsNothing(t *testing.T) {
	// No tags: nothing is claimed, so a client would list an empty gate.
	bare := nostr.Event{Kind: Kind, Sig: "00"}
	if err := checkEvent(bare); !errors.Is(err, ErrEmptyEvent) {
		t.Fatalf("empty advertisement = %v, want ErrEmptyEvent", err)
	}

	// The wrong kind would publish something that is not an advertisement under
	// the advertisement's name.
	wrongKind := signedAdvert()
	wrongKind.Kind = 1
	if err := checkEvent(wrongKind); err == nil {
		t.Fatal("a non-advertisement kind must be refused")
	}

	// Unsigned: a relay would reject it, and sending it wastes the round trip.
	unsigned := signedAdvert()
	unsigned.Sig = ""
	if err := checkEvent(unsigned); err == nil {
		t.Fatal("an unsigned advertisement must be refused")
	}

	if err := checkEvent(signedAdvert()); err != nil {
		t.Fatalf("a well-formed advertisement must pass: %v", err)
	}
}

func TestRunDoesNothingWhenDisabled(t *testing.T) {
	rec := &recorder{result: Result{Accepted: 1}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	Run(ctx, rec, Config{Enabled: false, Relays: []string{"wss://a"}}, func() (nostr.Event, error) {
		return signedAdvert(), nil
	}, func(error) {})

	if rec.callCnt != 0 {
		t.Fatalf("a disabled publisher sent %d events; it must send none", rec.callCnt)
	}
}

func TestRunPublishesImmediately(t *testing.T) {
	rec := &recorder{result: Result{Accepted: 2}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		Run(ctx, rec, Config{Enabled: true, Relays: []string{"wss://a", "wss://b"}, Republish: time.Hour},
			func() (nostr.Event, error) { return signedAdvert(), nil },
			func(error) {})
		close(done)
	}()

	// An operator who just turned this on must not wait an interval to be findable.
	deadline := time.After(2 * time.Second)
	for {
		rec.mu.Lock()
		n := rec.callCnt
		rec.mu.Unlock()
		if n >= 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("the first publish did not happen immediately")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.relays[0]) != 2 {
		t.Fatalf("published to %d relays, want the 2 configured", len(rec.relays[0]))
	}
	if rec.sent[0].Kind != Kind {
		t.Fatalf("published kind %d, want %d", rec.sent[0].Kind, Kind)
	}
}

func TestRunReportsZeroAcceptanceAsFailure(t *testing.T) {
	// Every relay refused: "announced" must not be believed.
	rec := &recorder{result: Result{Accepted: 0, Failed: []RelayFailure{
		{URL: "wss://a", Err: errors.New("refused")},
		{URL: "wss://b", Err: errors.New("refused")},
	}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var errs []error
	done := make(chan struct{})
	go func() {
		Run(ctx, rec, Config{Enabled: true, Relays: []string{"wss://a", "wss://b"}, Republish: time.Hour},
			func() (nostr.Event, error) { return signedAdvert(), nil },
			func(e error) { mu.Lock(); errs = append(errs, e); mu.Unlock() })
		close(done)
	}()

	deadline := time.After(2 * time.Second)
	for {
		mu.Lock()
		got := len(errs)
		mu.Unlock()
		if got > 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("zero acceptance produced no error report")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	var sawNoRelay bool
	for _, e := range errs {
		if errors.Is(e, ErrNoRelayAccepted) {
			sawNoRelay = true
		}
	}
	if !sawNoRelay {
		t.Fatalf("errors were %v, want ErrNoRelayAccepted among them", errs)
	}
}

func TestRunReportsOneRelayRefusingButKeepsGoingWithOneAccepted(t *testing.T) {
	// Partial failure: one relay refused, one accepted. That is a report, not a
	// failure -- the advertisement did land.
	rec := &recorder{result: Result{Accepted: 1, Failed: []RelayFailure{
		{URL: "wss://dead", Err: errors.New("connection refused")},
	}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var errs []error
	go Run(ctx, rec, Config{Enabled: true, Relays: []string{"wss://dead", "wss://live"}, Republish: time.Hour},
		func() (nostr.Event, error) { return signedAdvert(), nil },
		func(e error) { mu.Lock(); errs = append(errs, e); mu.Unlock() })

	deadline := time.After(2 * time.Second)
	for {
		mu.Lock()
		got := len(errs)
		mu.Unlock()
		if got > 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("a refused relay produced no report")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()

	mu.Lock()
	defer mu.Unlock()
	for _, e := range errs {
		if errors.Is(e, ErrNoRelayAccepted) {
			t.Fatalf("one accepted relay must not be reported as total failure: %v", e)
		}
	}
	found := false
	for _, e := range errs {
		if strings.Contains(e.Error(), "wss://dead") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the refusing relay was not named in %v", errs)
	}
}

func TestPoolRefusesNilPoolAndNoRelays(t *testing.T) {
	ctx := context.Background()
	if _, err := (Pool{}).Publish(ctx, []string{"wss://a"}, signedAdvert()); err == nil {
		t.Fatal("a nil pool must return an error, not panic")
	}
	if _, err := (Pool{Pool: nostr.NewSimplePool(ctx)}).Publish(ctx, nil, signedAdvert()); err == nil {
		t.Fatal("no relays must be an error")
	}
}

// TestPoolPublishDrainsAcceptance is the property the previous announce code in
// tollgate-cvm lost: PublishMany streams results, and a caller that ignores the
// stream turns total failure into a success log. This asserts the counter really
// reflects the stream, using a relay URL that cannot resolve so every result is a
// failure -- accepted must be 0, not "unknown".
func TestPoolPublishDrainsAcceptance(t *testing.T) {
	if testing.Short() {
		t.Skip("network reachability: not run under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := Pool{Pool: nostr.NewSimplePool(ctx), Timeout: 2 * time.Second}
	res, err := p.Publish(ctx, []string{"wss://127.0.0.1:1"}, signedAdvert())
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if res.Accepted != 0 {
		t.Fatalf("an unreachable relay was counted as accepting (%d); the result stream is not being drained", res.Accepted)
	}
	if res.OK() {
		t.Fatal("OK() must be false when nothing accepted")
	}
	if len(res.Failed) == 0 {
		t.Fatal("the failure was not recorded")
	}
}
