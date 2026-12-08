package uplink

// The merchant seam.
//
// merchant.SaleAdmission is a one-method interface ("may a new ordinary sale
// start, and why not"). Gate satisfies it directly via AdmitSale, so the
// wiring needs no adapter type and no import of merchant from here (that would
// be a cycle: merchant is its own module and the root module imports it).
//
// These tests pin the seam, because a silent mismatch means a sale is allowed
// when nothing measured the path.

import (
	"testing"
	"time"
)

// admission is the exact method set of merchant.SaleAdmission, repeated here so
// this package can assert conformance without importing merchant.
type admission interface {
	AdmitSale() (bool, string)
}

func carryingSnapshot(at time.Time) Snapshot {
	return Snapshot{
		SchemaVersion: SchemaVersion,
		PathID:        "wan",
		BootID:        "boot-1",
		WrittenAt:     at,
		Evidence: []Evidence{{
			Source:     "probe",
			Name:       "customer-path",
			Measured:   true,
			ObservedAt: at,
			ValidForMS: 30000,
			Outcome:    OutcomeCarrying,
			Bytes:      1448,
		}},
	}
}

func TestGateSatisfiesTheMerchantInterface(t *testing.T) {
	var a admission = NewGate(nil)
	ok, reason := a.AdmitSale()
	if ok {
		t.Fatal("a fresh Gate admitted a sale before any evidence existed")
	}
	if reason == "" {
		t.Fatal("refused without a reason token: the merchant would report nothing")
	}
}

func TestGateAdmitsFreshMeasuredEvidence(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := NewGate(func() time.Time { return now })

	if v := g.Evaluate(carryingSnapshot(now), Required{"customer-path"}); !v.Allowed {
		t.Fatalf("fresh measured evidence was refused: %s", v.Explanation)
	}
	var a admission = g
	if ok, reason := a.AdmitSale(); !ok {
		t.Fatalf("adapter refused a sale the gate allowed: %s", reason)
	}
}

func TestGateDeniesOnceEvidenceExpiresWithoutNewEvaluate(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := NewGate(func() time.Time { return now })
	g.Evaluate(carryingSnapshot(now), Required{"customer-path"})

	var a admission = g
	if ok, _ := a.AdmitSale(); !ok {
		t.Fatal("refused while the evidence was still fresh")
	}

	// A cached "allowed" may not outlive its evidence: the producer stopping
	// must not keep a stale decision alive.
	now = now.Add(31 * time.Second)
	ok, reason := a.AdmitSale()
	if ok {
		t.Fatal("admitted a sale after the evidence expired with no new Evaluate")
	}
	if reason == "" {
		t.Fatal("expiry denial carried no reason token")
	}
}

func TestGateDeniesReportedOnlyEvidence(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := NewGate(func() time.Time { return now })
	snap := carryingSnapshot(now)
	// Same shape, but this router did not measure it.
	snap.Evidence[0].Source = "customer"
	snap.Evidence[0].Measured = false

	g.Evaluate(snap, Required{"customer-path"})
	var a admission = g
	if ok, _ := a.AdmitSale(); ok {
		t.Fatal("admitted a sale on reported-only evidence")
	}
}

func TestGateDeniesNotCarrying(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := NewGate(func() time.Time { return now })
	snap := carryingSnapshot(now)
	snap.Evidence[0].Outcome = OutcomeDegraded

	g.Evaluate(snap, Required{"customer-path"})
	var a admission = g
	ok, reason := a.AdmitSale()
	if ok {
		t.Fatal("admitted a sale on a degraded path")
	}
	if reason != "not-carrying" {
		t.Fatalf("reason = %q, want not-carrying", reason)
	}
}

func TestGateDeniesWithNoRequiredProbes(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := NewGate(func() time.Time { return now })
	// A policy with nothing to measure cannot conclude the path is healthy.
	g.Evaluate(carryingSnapshot(now), nil)
	var a admission = g
	if ok, _ := a.AdmitSale(); ok {
		t.Fatal("admitted a sale with no required probes configured")
	}
}
