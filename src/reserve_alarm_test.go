package main

import (
	"context"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/reserve"
)

// stubBalance is a wallet that reports a number this test controls.
type stubBalance struct{ sat uint64 }

func (s *stubBalance) GetBalance() uint64 { return s.sat }

// A router that configured no alarm must be silent: the zero value is "no
// feature", not "warn about everything".
func TestReserveAlarmSilentWhenNotConfigured(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Run with a zero policy: the loop must return immediately.
	done := make(chan struct{})
	go func() {
		runReserveLoop(ctx, reserve.Policy{}, &stubBalance{sat: 0}, 10*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("an unconfigured alarm did not return: it would tick forever for nothing")
	}
}

// A nil balance source must not panic: the wiring may run before a merchant
// exists.
func TestReserveAlarmNilSourceIsSafe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runReserveLoop(ctx, reserve.Policy{AlarmBelowSat: 100}, nil, 10*time.Millisecond)
}

// The critical case: an empty wallet must alarm but must NOT make the bootstrap
// require funding. This is the roadmap's explicit constraint, pinned here
// because this file is where a "just add a check" change would go wrong.
func TestEmptyWalletAlarmsButDoesNotBlockSelling(t *testing.T) {
	p := reservePolicyFrom(100, 0, false)
	alarm, raised := p.Evaluate(reserve.State{BalanceSat: 0, ObservedAt: time.Now()})
	if !raised {
		t.Fatal("an empty wallet raised no alarm")
	}
	if alarm.Level != "critical" {
		t.Fatalf("empty wallet level = %q, want critical", alarm.Level)
	}

	// And the thing that must stay true regardless.
	if p.RequiresFunding() {
		t.Fatal("an alarm policy made funding a prerequisite")
	}
	if ok, _ := reserve.BootstrapAllowed(); !ok {
		t.Fatal("the zero-float bootstrap was blocked by a reserve policy")
	}
}

// Pre-funding enabled must still not become a prerequisite.
func TestPrefundingEnabledStillDoesNotRequireFunding(t *testing.T) {
	p := reservePolicyFrom(100, 500, true)
	if p.RequiresFunding() {
		t.Fatal("enabling pre-funding made funding a prerequisite")
	}
	if ok, _ := reserve.BootstrapAllowed(); !ok {
		t.Fatal("pre-funding blocked the bootstrap")
	}
	// Headroom is advisory: it reports, it does not enforce.
	if _, ok := p.Headroom(reserve.State{BalanceSat: 0}); !ok {
		t.Fatal("headroom was not reported for a funded-target policy")
	}
}

// The loop must actually read the balance and change state over time, not just
// run once.
func TestReserveAlarmObservesChangingBalance(t *testing.T) {
	src := &stubBalance{sat: 1000}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lastAlarmLevel = ""
	go runReserveLoop(ctx, reservePolicyFrom(100, 0, false), src, 5*time.Millisecond)

	// Above the alarm: nothing should be standing.
	time.Sleep(30 * time.Millisecond)
	if lastAlarmLevel != "" {
		t.Fatalf("alarmed at 1000 sat with a 100 sat threshold: %q", lastAlarmLevel)
	}

	// Drop below: the loop must notice.
	src.sat = 50
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if lastAlarmLevel == "warning" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("loop did not notice a balance of 50 sat below a 100 sat threshold")
}

// Recovery must be reported, so an operator is not left with a stale warning as
// the last thing they saw.
func TestReserveAlarmClearsOnRecovery(t *testing.T) {
	src := &stubBalance{sat: 10}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lastAlarmLevel = ""
	go runReserveLoop(ctx, reservePolicyFrom(100, 0, false), src, 5*time.Millisecond)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && lastAlarmLevel != "warning" {
		time.Sleep(5 * time.Millisecond)
	}
	if lastAlarmLevel != "warning" {
		t.Fatal("never alarmed at 10 sat below a 100 sat threshold")
	}

	src.sat = 5000
	for time.Now().Before(deadline) {
		if lastAlarmLevel == "" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("alarm did not clear after the balance recovered")
}
