package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/reserve"
)

// stubBalance is a wallet that reports a number this test controls.
//
// The number is atomic because the loop reads it from another goroutine while
// the test writes it: a plain uint64 here is a real data race, not a test
// detail, and -race caught exactly that.
type stubBalance struct{ sat atomic.Uint64 }

func (s *stubBalance) GetBalance() uint64 { return s.sat.Load() }

// waitLevel polls the alarm state until it matches, or fails.
func waitLevel(t *testing.T, st *alarmState, want string, why string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st.get() == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("%s (level = %q, want %q)", why, st.get(), want)
}

// A router that configured no alarm must be silent: the zero value is "no
// feature", not "warn about everything".
func TestReserveAlarmSilentWhenNotConfigured(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		runReserveLoop(ctx, reserve.Policy{}, &stubBalance{}, 10*time.Millisecond)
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
	if _, ok := p.Headroom(reserve.State{BalanceSat: 0}); !ok {
		t.Fatal("headroom was not reported for a funded-target policy")
	}
}

// The loop must read the balance repeatedly and react to a change, not just
// look once at startup.
func TestReserveAlarmObservesChangingBalance(t *testing.T) {
	src := &stubBalance{}
	src.sat.Store(1000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st := &alarmState{}
	go runReserveLoopWith(ctx, reservePolicyFrom(100, 0, false), src, 2*time.Millisecond, st)

	// Above the alarm: nothing standing.
	time.Sleep(30 * time.Millisecond)
	if got := st.get(); got != "" {
		t.Fatalf("alarmed at 1000 sat with a 100 sat threshold: %q", got)
	}

	src.sat.Store(50)
	waitLevel(t, st, "warning", "loop did not notice 50 sat below a 100 sat threshold")
}

// Recovery must be reported, so an operator is not left with a stale warning
// as the last thing they saw.
func TestReserveAlarmClearsOnRecovery(t *testing.T) {
	src := &stubBalance{}
	src.sat.Store(10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st := &alarmState{}
	go runReserveLoopWith(ctx, reservePolicyFrom(100, 0, false), src, 2*time.Millisecond, st)

	waitLevel(t, st, "warning", "never alarmed at 10 sat below a 100 sat threshold")

	src.sat.Store(5000)
	waitLevel(t, st, "", "alarm did not clear after the balance recovered")
}

// An empty wallet is critical, not merely a warning.
func TestReserveAlarmEmptyWalletIsCritical(t *testing.T) {
	src := &stubBalance{} // zero
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st := &alarmState{}
	go runReserveLoopWith(ctx, reservePolicyFrom(100, 0, false), src, 2*time.Millisecond, st)

	waitLevel(t, st, "critical", "an empty wallet did not raise a critical alarm")
}

// Two independent loops must not share state: a degraded merchant replaced by a
// full one would otherwise inherit the old one's alarm.
func TestAlarmStateIsNotSharedBetweenLoops(t *testing.T) {
	low := &stubBalance{}
	low.sat.Store(0)
	high := &stubBalance{}
	high.sat.Store(10000)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lowSt := &alarmState{}
	highSt := &alarmState{}
	go runReserveLoopWith(ctx, reservePolicyFrom(100, 0, false), low, 2*time.Millisecond, lowSt)
	go runReserveLoopWith(ctx, reservePolicyFrom(100, 0, false), high, 2*time.Millisecond, highSt)

	waitLevel(t, lowSt, "critical", "the low-balance loop never alarmed")
	time.Sleep(30 * time.Millisecond)
	if got := highSt.get(); got != "" {
		t.Fatalf("the funded loop inherited an alarm from the other: %q", got)
	}
}
