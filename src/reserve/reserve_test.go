package reserve

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// The default policy is "no reserve, no alarm", and it must not raise anything.
func TestZeroPolicyIsSilent(t *testing.T) {
	var p Policy
	if _, ok := p.Evaluate(State{BalanceSat: 0, ObservedAt: t0}); ok {
		t.Fatal("zero policy raised an alarm")
	}
	if _, ok := p.Headroom(State{BalanceSat: 0, ObservedAt: t0}); ok {
		t.Fatal("zero policy reported headroom")
	}
}

// The central negative rule: a funded wallet is never a prerequisite.
func TestFundingIsNeverAPrerequisite(t *testing.T) {
	for _, p := range []Policy{
		{},
		{AlarmBelowSat: 1000},
		{PrefundingEnabled: true, TargetSat: 10000},
		{PrefundingEnabled: false, AlarmBelowSat: 5000, TargetSat: 20000},
	} {
		if p.RequiresFunding() {
			t.Fatalf("policy requires funding: %+v", p)
		}
		if ok, why := BootstrapAllowed(); !ok {
			t.Fatalf("bootstrap blocked: %s", why)
		}
	}
}

func TestAlarmBelowThreshold(t *testing.T) {
	p := Policy{AlarmBelowSat: 1000}
	a, ok := p.Evaluate(State{BalanceSat: 999, ObservedAt: t0})
	if !ok || a.Level != "warning" {
		t.Fatalf("alarm = %+v ok=%v", a, ok)
	}
	if !a.At.Equal(t0) {
		t.Fatalf("alarm timestamp = %v", a.At)
	}
	// At the threshold it is not yet low.
	if _, ok := p.Evaluate(State{BalanceSat: 1000, ObservedAt: t0}); ok {
		t.Fatal("alarm raised at the threshold")
	}
}

func TestEmptyWalletIsCriticalButStillSells(t *testing.T) {
	p := Policy{AlarmBelowSat: 1000}
	a, ok := p.Evaluate(State{BalanceSat: 0, ObservedAt: t0})
	if !ok || a.Level != "critical" {
		t.Fatalf("alarm = %+v", a)
	}
	// The message must not imply selling is blocked.
	if ok, _ := BootstrapAllowed(); !ok {
		t.Fatal("empty wallet blocked the bootstrap")
	}
}

// An unknown balance must not raise an alarm, and must not block anything.
func TestUnknownBalanceIsSilent(t *testing.T) {
	p := Policy{AlarmBelowSat: 1000, TargetSat: 5000}
	if _, ok := p.Evaluate(State{BalanceSat: -1, ObservedAt: t0}); ok {
		t.Fatal("unknown balance raised an alarm")
	}
	if _, ok := p.Headroom(State{BalanceSat: -1, ObservedAt: t0}); ok {
		t.Fatal("unknown balance reported headroom")
	}
}

func TestHeadroomIsAdvisory(t *testing.T) {
	p := Policy{TargetSat: 5000}
	if h, ok := p.Headroom(State{BalanceSat: 1000, ObservedAt: t0}); !ok || h != 4000 {
		t.Fatalf("headroom = %d ok=%v", h, ok)
	}
	// Above target is negative headroom, not an error and not a block.
	if h, ok := p.Headroom(State{BalanceSat: 9000, ObservedAt: t0}); !ok || h != -4000 {
		t.Fatalf("headroom = %d ok=%v", h, ok)
	}
}

// The alarm is an output: it never changes whether a sale is allowed.
func TestAlarmDoesNotGateSales(t *testing.T) {
	p := Policy{AlarmBelowSat: 100000, PrefundingEnabled: true, TargetSat: 200000}
	if _, ok := p.Evaluate(State{BalanceSat: 0, ObservedAt: t0}); !ok {
		t.Fatal("expected an alarm to have been raised for this test to mean anything")
	}
	if ok, _ := BootstrapAllowed(); !ok {
		t.Fatal("an alarm blocked the bootstrap")
	}
	if p.RequiresFunding() {
		t.Fatal("an alarm made funding a prerequisite")
	}
}
