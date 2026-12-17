package main

import (
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
)

func TestUplinkGateModeDefaultsToOff(t *testing.T) {
	for _, raw := range []string{"", "   ", "OFF", "Off"} {
		mode, ok := uplinkGateMode(raw)
		if !ok {
			t.Fatalf("%q rejected", raw)
		}
		if mode != "off" {
			t.Fatalf("%q -> %q, want off", raw, mode)
		}
	}
}

func TestUplinkGateModeAcceptsTheThreeModes(t *testing.T) {
	for _, want := range []string{"off", "observe", "enforce"} {
		if got, ok := uplinkGateMode(want); !ok || got != want {
			t.Fatalf("%q -> %q (ok=%v)", want, got, ok)
		}
	}
}

// A typo must not silently become "enforce": that would refuse sales for a
// reason the operator never asked for.
func TestUplinkGateModeRejectsTypos(t *testing.T) {
	for _, raw := range []string{"enforced", "on", "true", "1", "observ"} {
		mode, ok := uplinkGateMode(raw)
		if ok {
			t.Fatalf("%q was accepted as %q", raw, mode)
		}
		if mode != "off" {
			t.Fatalf("%q fell back to %q, want off", raw, mode)
		}
	}
}

// Off installs nothing at all: the merchant must keep its previous behaviour,
// so gateFor returns nil and the merchant sees no policy.
func TestGateForOffInstallsNothing(t *testing.T) {
	gate := uplink.NewGate(nil)
	if got := gateFor("off", gate, nil); got != nil {
		t.Fatalf("off installed %T, want nil", got)
	}
}

// Enforce hands the merchant the Gate itself, so a denial refuses.
func TestGateForEnforceRefuses(t *testing.T) {
	gate := uplink.NewGate(nil) // never evaluated: denies
	got := gateFor("enforce", gate, nil)
	a, ok := got.(interface{ AdmitSale() (bool, string) })
	if !ok {
		t.Fatalf("enforce installed %T, which has no AdmitSale", got)
	}
	if allowed, reason := a.AdmitSale(); allowed || reason == "" {
		t.Fatalf("enforce admitted an unevaluated gate: allowed=%v reason=%q", allowed, reason)
	}
}

// Observe never refuses, but still reports what the gate decided — so an
// operator can watch the judgement before arming it.
func TestGateForObserveAllowsButReports(t *testing.T) {
	gate := uplink.NewGate(nil) // denies
	var said bool
	var saidReason string
	got := gateFor("observe", gate, func(allowed bool, reason string) {
		said = true
		saidReason = reason
		if allowed {
			t.Error("observedGate reported the unevaluated gate as allowing")
		}
	})
	a, ok := got.(interface{ AdmitSale() (bool, string) })
	if !ok {
		t.Fatalf("observe installed %T, which has no AdmitSale", got)
	}
	if allowed, _ := a.AdmitSale(); !allowed {
		t.Fatal("observe mode refused a sale: it must never refuse")
	}
	if !said {
		t.Fatal("observe mode did not report the gate's decision")
	}
	if saidReason == "" {
		t.Fatal("observe mode reported a denial with no reason")
	}
}

// Observe must not resurrect a passing decision when the evidence is stale:
// the report is the gate's, unchanged.
func TestObserveReportsExpiredEvidenceAsDenied(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	gate := uplink.NewGate(func() time.Time { return now })
	gate.Evaluate(uplink.Snapshot{
		SchemaVersion: uplink.SchemaVersion,
		PathID:        "wan",
		BootID:        "b",
		WrittenAt:     now,
		Evidence: []uplink.Evidence{{
			Source:     "probe",
			Name:       "customer-path",
			Measured:   true,
			ObservedAt: now,
			ValidForMS: 30000,
			Outcome:    uplink.OutcomeCarrying,
			Bytes:      1448,
		}},
	}, uplink.Required{"customer-path"})

	var reportedAllows bool
	got := gateFor("observe", gate, func(allowed bool, _ string) { reportedAllows = allowed })
	a := got.(interface{ AdmitSale() (bool, string) })

	if allowed, _ := a.AdmitSale(); !allowed {
		t.Fatal("observe refused a fresh-purchase while evidence was valid")
	}
	if !reportedAllows {
		t.Fatal("observe reported a denial for valid evidence")
	}

	now = now.Add(31 * time.Second) // evidence expired, no new Evaluate
	if allowed, _ := a.AdmitSale(); !allowed {
		t.Fatal("observe refused after expiry: it must never refuse")
	}
	if reportedAllows {
		t.Fatal("observe still reported the gate as allowing after its evidence expired")
	}
}
