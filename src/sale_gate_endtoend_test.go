package main

// A real uplink.Gate driving the merchant's refusal, end to end.
//
// The merchant's own tests use a stub policy to prove the seam works. These use
// the gate the production wiring actually installs, so they fail if the two
// ever drift — a renamed method or changed signature shows up here rather than
// as a router that silently keeps selling when it cannot carry traffic.

import (
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
)

func carryingSnapshot(now time.Time, validityMS int64) uplink.Snapshot {
	return uplink.Snapshot{
		SchemaVersion: uplink.SchemaVersion,
		PathID:        "default-route",
		WrittenAt:     now,
		Evidence: []uplink.Evidence{{
			Source:     "probe",
			Name:       uplink.ProbeEvidenceName,
			Measured:   true,
			ObservedAt: now,
			ValidForMS: validityMS,
			Outcome:    uplink.OutcomeCarrying,
			Bytes:      1448,
		}},
	}
}

// installGate mirrors installSaleGate without config or logging.
func installGate(t *testing.T, m *merchant.Merchant, mode string, g *uplink.Gate) {
	t.Helper()
	setter, ok := any(m).(interface{ SetSaleAdmission(merchant.SaleAdmission) })
	if !ok {
		t.Fatal("Merchant does not take a SaleAdmission: the wiring would silently not install")
	}
	admission := gateFor(mode, g, nil)
	if admission == nil {
		return
	}
	sa, ok := admission.(merchant.SaleAdmission)
	if !ok {
		t.Fatalf("%T does not satisfy merchant.SaleAdmission", admission)
	}
	setter.SetSaleAdmission(sa)
}

// The gate a router has before any probe has run must refuse: not measuring
// the path must never read as "the path is fine".
func TestRealGateRefusesBeforeAnyMeasurement(t *testing.T) {
	m := &merchant.Merchant{}
	installGate(t, m, "enforce", uplink.NewGate(time.Now))

	refused, reason := m.SaleRefused()
	if !refused {
		t.Fatal("an unmeasured Gate allowed a sale")
	}
	if reason == "" {
		t.Fatal("refused with no reason: the customer notice would say nothing")
	}
}

// A carrying measurement must let the sale through.
func TestRealGateAllowsAfterACarryingMeasurement(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := uplink.NewGate(func() time.Time { return now })
	g.Evaluate(carryingSnapshot(now, 60000), uplink.Required{uplink.ProbeEvidenceName})

	m := &merchant.Merchant{}
	installGate(t, m, "enforce", g)

	if refused, reason := m.SaleRefused(); refused {
		t.Fatalf("a carrying path was refused: %s", reason)
	}
}

// Freshness is enforced where the money is decided, not only in the probe
// loop: if the loop dies, the router must stop selling on its own.
func TestRealGateStopsSellingWhenEvidenceGoesStale(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := uplink.NewGate(func() time.Time { return now })
	g.Evaluate(carryingSnapshot(now, 30000), uplink.Required{uplink.ProbeEvidenceName})

	m := &merchant.Merchant{}
	installGate(t, m, "enforce", g)
	if refused, _ := m.SaleRefused(); refused {
		t.Fatal("refused while the evidence was fresh")
	}

	now = now.Add(31 * time.Second) // the loop stopped; nothing re-evaluated
	refused, reason := m.SaleRefused()
	if !refused {
		t.Fatal("kept selling on evidence that had expired: a dead probe loop must stop sales")
	}
	if reason == "" {
		t.Fatal("staleness refusal carried no reason")
	}
}

// Reported-only evidence is what a client claims, not what this router saw.
func TestRealGateIgnoresReportedOnlyEvidence(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := uplink.NewGate(func() time.Time { return now })
	snap := carryingSnapshot(now, 60000)
	snap.Evidence[0].Measured = false
	snap.Evidence[0].Source = "client"
	g.Evaluate(snap, uplink.Required{uplink.ProbeEvidenceName})

	m := &merchant.Merchant{}
	installGate(t, m, "enforce", g)
	if refused, _ := m.SaleRefused(); !refused {
		t.Fatal("allowed a sale on evidence the customer reported")
	}
}

// observe never refuses, whatever the gate thinks.
func TestObserveModeNeverRefusesEvenWhenDenied(t *testing.T) {
	m := &merchant.Merchant{}
	installGate(t, m, "observe", uplink.NewGate(time.Now)) // unmeasured: denies

	if refused, _ := m.SaleRefused(); refused {
		t.Fatal("observe mode refused a sale: it must only report")
	}
}

// off installs nothing at all: the pre-existing behaviour every deployment
// that has not opted in relies on.
func TestOffInstallsNothingAndSellsAsBefore(t *testing.T) {
	m := &merchant.Merchant{}
	installGate(t, m, "off", uplink.NewGate(time.Now))

	if refused, _ := m.SaleRefused(); refused {
		t.Fatal("off refused a sale: a router that has not opted in must be unchanged")
	}
}
