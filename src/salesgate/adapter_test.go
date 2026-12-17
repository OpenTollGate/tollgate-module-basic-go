package salesgate

import (
	"context"
	"testing"
	"time"
)

// An adaptor with no gate must refuse. This is the shape the merchant sees on a
// router whose wiring failed half-way: nothing installed, nothing sold.
func TestMerchantGateAdapterRefusesWithoutAGate(t *testing.T) {
	var a *MerchantGateAdapter
	if r := a.RefusalReason(); r == "" {
		t.Fatal("a nil adaptor opened sales")
	}
	empty := &MerchantGateAdapter{}
	if r := empty.RefusalReason(); r == "" {
		t.Fatal("an adaptor with no gate opened sales")
	}
}

func TestMerchantGateAdapterPassesTheRefusalReasonThrough(t *testing.T) {
	a := &MerchantGateAdapter{
		Gate: &Gate{
			Policy:     stubPolicy{d: Decision{Sell: false, State: "down", Reason: "customer path is stale"}},
			Advertiser: &recordingAdvertiser{},
			Payments:   &recordingPayments{},
		},
	}
	if r := a.RefusalReason(); r != "customer path is stale" {
		t.Fatalf("reason = %q; the policy's words must reach the customer", r)
	}
}

// A refusal with no reason still refuses, but the customer gets a sentence rather
// than a silent no.
func TestMerchantGateAdapterNeverReturnsAnEmptyRefusal(t *testing.T) {
	a := &MerchantGateAdapter{
		Gate: &Gate{
			Policy:     stubPolicy{d: Decision{Sell: false, State: "unknown"}},
			Advertiser: &recordingAdvertiser{},
			Payments:   &recordingPayments{},
		},
	}
	if r := a.RefusalReason(); r == "" {
		t.Fatal("returned an empty reason, which the merchant would read as permission")
	}
}

func TestMerchantGateAdapterOpensWhenThePolicyPermits(t *testing.T) {
	adv := &StaticAdvertiser{}
	pay := &SwitchPayments{}
	a := &MerchantGateAdapter{
		Gate: &Gate{
			Policy:     stubPolicy{d: Decision{Sell: true, State: "up", Reason: "carrying"}},
			Advertiser: adv,
			Payments:   pay,
		},
	}
	if r := a.RefusalReason(); r != "" {
		t.Fatalf("a permitting policy was reported as refusing: %q", r)
	}
	if !adv.Listed() {
		t.Fatal("evaluating did not publish the offer")
	}
	if _, open := pay.Allow(); !open {
		t.Fatal("evaluating did not open the payment switch")
	}
}

// The cache must expire: a seller that answers from a stale cached "yes" keeps
// selling after its evidence went stale, which is the exact failure the gate exists
// to prevent.
func TestMerchantGateAdapterCacheExpires(t *testing.T) {
	permit := true
	now := time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)
	a := &MerchantGateAdapter{
		Gate: &Gate{
			Policy:     policyFunc(func() Decision { return Decision{Sell: permit, State: "up"} }),
			Advertiser: &StaticAdvertiser{},
			Payments:   &SwitchPayments{},
			Now:        func() time.Time { return now },
		},
		Every: 10 * time.Second,
		Now:   func() time.Time { return now },
	}
	if r := a.RefusalReason(); r != "" {
		t.Fatalf("expected permission, got %q", r)
	}

	// The shop closes, but the cached answer is still inside its window.
	permit = false
	if r := a.RefusalReason(); r != "" {
		t.Fatalf("cache did not hold within the window: %q", r)
	}

	// Past the window, the gate is re-asked and the refusal is visible.
	now = now.Add(11 * time.Second)
	if r := a.RefusalReason(); r == "" {
		t.Fatal("a stale cached permission survived its window")
	}
}

var _ = context.Background
