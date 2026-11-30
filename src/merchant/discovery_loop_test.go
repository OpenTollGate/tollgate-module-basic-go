package merchant

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// countPublisher counts accepted publishes.
func countPublisher(n *atomic.Int64) relayPublisher {
	return func(_ context.Context, _ string, _ nostr.Event) error {
		n.Add(1)
		return nil
	}
}

// TestLoopPublishesImmediatelyThenOnInterval asserts the CADENCE, not merely
// that the loop ran: the first publish happens before any tick could fire,
// and subsequent ones follow the interval.
//
// Deliberately load-tolerant. An earlier version asserted "exactly 1 publish
// after 20ms" and flaked under the go-battery's parallel module load, where
// the goroutine may not be scheduled within that window. Wall-clock windows
// that tight measure the machine, not the code. Instead: poll until the first
// publish appears (bounded), which is true whether it took 1ms or 200ms, and
// then assert that reaching it did not require a tick -- the interval is an
// hour, so only the immediate publish can account for it.
func TestLoopPublishesImmediatelyThenOnInterval(t *testing.T) {
	var count atomic.Int64
	st := DiscoveryState{Enabled: true, Relays: []string{"wss://relay.a"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	build := func() (nostr.Event, error) {
		return nostr.Event{Kind: 10021, Tags: nostr.Tags{{"metric", "bytes"}}}, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// An hour: no tick can fire, so any publish observed is the immediate one.
		(&Merchant{}).startDiscoveryPublisherWith(ctx, st, time.Hour, countPublisher(&count), build, nil)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if count.Load() >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := count.Load(); got != 1 {
		t.Fatalf("with a one-hour interval, %d publish(es) appeared; want exactly 1 (the immediate publish, no tick)", got)
	}
	// And no second publish arrives, since no tick can have fired.
	time.Sleep(120 * time.Millisecond)
	if got := count.Load(); got != 1 {
		t.Fatalf("a second publish appeared with a one-hour interval: %d", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the publish loop did not stop when its context was cancelled")
	}
}

// TestLoopPublishesAgainOnInterval -- the other half of the cadence: a short
// interval must actually produce more publishes. Kept separate from the
// immediately-test so each asserts one thing and neither depends on tight
// wall-clock windows.
func TestLoopPublishesAgainOnInterval(t *testing.T) {
	var count atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Merchant{}).startDiscoveryPublisherWith(ctx,
			DiscoveryState{Enabled: true, Relays: []string{"wss://relay.a"}},
			20*time.Millisecond, countPublisher(&count),
			func() (nostr.Event, error) { return nostr.Event{Kind: 10021}, nil }, nil)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if count.Load() >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if got := count.Load(); got < 3 {
		t.Fatalf("with a 20ms interval over ~3s, only %d publishes; republishing is broken", got)
	}
}

// TestLoopStopsOnContextCancel -- a loop that outlives its context is a
// goroutine leak on every config reload.
func TestLoopStopsOnContextCancel(t *testing.T) {
	var count atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Merchant{}).startDiscoveryPublisherWith(ctx,
			DiscoveryState{Enabled: true, Relays: []string{"wss://relay.a"}},
			time.Hour, countPublisher(&count),
			func() (nostr.Event, error) { return nostr.Event{Kind: 10021}, nil }, nil)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop still running 2s after cancel; that is a goroutine leak")
	}
}

// TestLoopDisabledReturnsImmediately -- the disabled loop must not even start.
// No goroutine, no ticker, no socket.
func TestLoopDisabledReturnsImmediately(t *testing.T) {
	var count atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Merchant{}).startDiscoveryPublisherWith(ctx,
			DiscoveryState{Enabled: false, Relays: []string{"wss://relay.a"}},
			time.Hour, countPublisher(&count),
			func() (nostr.Event, error) { return nostr.Event{Kind: 10021}, nil }, nil)
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("a disabled publisher did not return; it must not run a loop at all")
	}
	if got := count.Load(); got != 0 {
		t.Fatalf("disabled publisher published %d event(s)", got)
	}
}

// TestLoopSurvivesAFailedBuild -- a build error must not kill the loop. The
// gate keeps serving, and a later tick may succeed once the merchant recovers.
//
// The flag is atomic because the loop goroutine reads it while the test
// goroutine writes it: this suite runs under -race, and a plain bool here is a
// genuine data race, not a test artefact. The first version used a bare bool
// and the battery (which is the only place -race is on) caught it.
func TestLoopSurvivesAFailedBuild(t *testing.T) {
	var count atomic.Int64
	var failing atomic.Bool
	failing.Store(true)
	build := func() (nostr.Event, error) {
		if failing.Load() {
			return nostr.Event{}, ErrDiscoveryNotConfigured
		}
		return nostr.Event{Kind: 10021}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Merchant{}).startDiscoveryPublisherWith(ctx,
			DiscoveryState{Enabled: true, Relays: []string{"wss://relay.a"}},
			20*time.Millisecond, countPublisher(&count), build, nil)
	}()

	// Let several ticks fail. The loop must still be alive afterwards.
	time.Sleep(100 * time.Millisecond)
	if got := count.Load(); got != 0 {
		t.Fatalf("published %d event(s) while every build was failing", got)
	}
	failing.Store(false)

	// Now it must recover: poll rather than sleep a fixed window, so this does
	// not measure the machine.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && count.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if got := count.Load(); got == 0 {
		t.Fatal("the loop never recovered after a failed build; one bad tick must not end publishing forever")
	}
}
