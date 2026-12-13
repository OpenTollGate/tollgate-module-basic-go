package merchant

import (
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/valve"
)

// The GrantAllotment seam contract.
//
// providercredit (src/providercredit) confirms a payment against a third-party
// provider's own invoice and then asks the merchant to apply the credit. By the
// time it calls GrantAllotment the money is already gone from the customer, so
// the two properties that matter are:
//
//  1. a successful call adds to the customer's watermark AND opens the gate;
//  2. a refused gate open leaves NO half-granted session — the allotment is
//     rolled back, because providercredit records a grant failure and an
//     operator would otherwise be reconciling a session that was granted twice
//     (the watermark path is additive) or granted without access.
//
// The harness is the renewal-after-expiry one: a real Merchant over the fake
// ndsctl on PATH, so the assertions are about this module's own ordering rather
// than about a router.

const grantMAC = "aa:bb:cc:dd:ee:01"

// TestGrantAllotmentAddsToWatermarkAndOpensGate is the provider-confirmed
// payment's happy path: the credit lands in the meter the router bills in and
// the enforcement layer authorises the client.
func TestGrantAllotmentAddsToWatermarkAndOpensGate(t *testing.T) {
	ndsctl := installRenewalNdsctl(t)
	// NoDogSplash does not hold the client as Authenticated: the gate really is
	// shut and the authorisation is what has to open it. With the default
	// registered/authenticated fixture the valve short-circuits ("already
	// Authenticated"), which would test nothing about the grant.
	ndsctl.setRegistered(t, false)
	m, _ := newRenewalMerchant(t, "milliseconds")
	_ = valve.CloseGate(grantMAC)

	const allotment = uint64(3 * renewalStepMS)

	if err := m.GrantAllotment(grantMAC, allotment); err != nil {
		t.Fatalf("GrantAllotment returned error: %v", err)
	}

	session, err := m.GetSession(grantMAC)
	if err != nil {
		t.Fatalf("GetSession after GrantAllotment: %v", err)
	}
	if session == nil {
		t.Fatal("GrantAllotment left no session for the customer")
	}
	if session.Allotment != allotment {
		t.Fatalf("session allotment = %d, want %d", session.Allotment, allotment)
	}
	if session.Metric != "milliseconds" {
		t.Fatalf("session metric = %q, want the merchant's configured metric", session.Metric)
	}

	if auths := ndsctl.count(t, "AUTH "); auths != 1 {
		t.Fatalf("ndsctl auth calls = %d, want 1 (the grant must open the gate)", auths)
	}
}

// TestGrantAllotmentTopsUpLiveSessionWithoutMovingTheAnchor pins the additive
// half: a second provider payment for a customer whose session is still live
// grows the watermark instead of starting a fresh session, which is exactly
// what the Cashu and Lightning purchase paths do.
func TestGrantAllotmentTopsUpLiveSessionWithoutMovingTheAnchor(t *testing.T) {
	ndsctl := installRenewalNdsctl(t)
	ndsctl.setRegistered(t, false)
	m, _ := newRenewalMerchant(t, "milliseconds")
	_ = valve.CloseGate(grantMAC)

	if err := m.GrantAllotment(grantMAC, renewalStepMS); err != nil {
		t.Fatalf("first GrantAllotment: %v", err)
	}
	first, err := m.GetSession(grantMAC)
	if err != nil {
		t.Fatalf("GetSession after first grant: %v", err)
	}

	if err := m.GrantAllotment(grantMAC, 2*renewalStepMS); err != nil {
		t.Fatalf("second GrantAllotment: %v", err)
	}
	second, err := m.GetSession(grantMAC)
	if err != nil {
		t.Fatalf("GetSession after second grant: %v", err)
	}

	if second.Allotment != 3*renewalStepMS {
		t.Fatalf("allotment after top-up = %d, want %d", second.Allotment, 3*renewalStepMS)
	}
	if second.StartTime != first.StartTime {
		t.Fatalf("top-up moved the session anchor: %d -> %d", first.StartTime, second.StartTime)
	}
}

// TestGrantAllotmentGateFailureRollsTheAllotmentBack is the compensating action.
// The gate refuses, so the grant must leave the customer exactly as it found
// them: no session at all for a first purchase, and the previous watermark for
// a top-up. providercredit turns the returned error into a durable grant_failed
// record for an operator; a silently-applied allotment behind it would be
// access nobody paid for and a double grant on retry.
func TestGrantAllotmentGateFailureRollsTheAllotmentBack(t *testing.T) {
	ndsctl := installRenewalNdsctl(t)
	ndsctl.setRegistered(t, false)
	m, _ := newRenewalMerchant(t, "milliseconds")
	_ = valve.CloseGate(grantMAC)

	ndsctl.failAuth(t, true)

	if err := m.GrantAllotment(grantMAC, renewalStepMS); err == nil {
		t.Fatal("GrantAllotment succeeded while the gate refused the authorisation")
	}

	if _, err := m.GetSession(grantMAC); err == nil {
		t.Fatal("a refused grant left a session behind (half-granted customer)")
	}

	// The valve retries a refused authorisation (its auth-retry budget) and
	// records the verified state of every attempt; how many attempts it spends
	// is the valve's contract, not this seam's. What must NOT exist is a
	// session.
	if auths := ndsctl.count(t, "AUTH "); auths == 0 {
		t.Fatal("the gate was never asked to authorise the client, so this assertion would be vacuous")
	}

	// And a top-up of an EXISTING session must restore the prior watermark, not
	// leave the increment applied. The session is seeded directly (with the
	// gate shut and no valve timer installed) so the authorisation really is
	// attempted: a session created through a successful grant leaves an open
	// gate in the valve, and extending an already-open gate never asks ndsctl.
	const priorAllotment = uint64(renewalStepMS)
	m.sessionMu.Lock()
	m.customerSessions[grantMAC] = &CustomerSession{
		MacAddress: grantMAC,
		StartTime:  time.Now().Unix(),
		Metric:     "milliseconds",
		Allotment:  priorAllotment,
	}
	m.sessionMu.Unlock()
	_ = valve.CloseGate(grantMAC)
	ndsctl.setRegistered(t, false)

	ndsctl.failAuth(t, true)
	if err := m.GrantAllotment(grantMAC, 5*renewalStepMS); err == nil {
		t.Fatal("top-up succeeded while the gate refused the authorisation")
	}
	after, err := m.GetSession(grantMAC)
	if err != nil {
		t.Fatalf("GetSession after refused top-up: %v", err)
	}
	if after.Allotment != priorAllotment {
		t.Fatalf("refused top-up left the watermark at %d, want the previous %d", after.Allotment, priorAllotment)
	}
}

// TestMerchantDegradedGrantAllotmentRefuses keeps the degraded merchant honest:
// it refuses with the same wallet-not-initialized error every other money method
// uses, so providercredit records a grant failure instead of believing it
// granted access on a router with no wallet.
func TestMerchantDegradedGrantAllotmentRefuses(t *testing.T) {
	deg := &MerchantDegraded{}
	if err := deg.GrantAllotment(grantMAC, renewalStepMS); err == nil {
		t.Fatal("degraded merchant granted an allotment")
	}
}
