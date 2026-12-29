package merchant

import "testing"

// The RADIUS path must produce exactly the session a portal purchase would:
// same pricing, same watermark arithmetic, same gate. These tests reuse the
// renewal harness (fake ndsctl, one accepted mint at price_per_step 1) so the
// comparison is against the existing seam rather than a reimplementation.

func TestGrantRadiusCreditMilliseconds(t *testing.T) {
	ndsctl := installRenewalNdsctl(t)
	m, _ := newRenewalMerchant(t, "milliseconds")

	const sats = 4
	result, err := m.GrantRadiusCredit(renewalMAC, renewalMintURL, "sat", "radius-ref-1", sats)
	if err != nil {
		t.Fatalf("GrantRadiusCredit: %v", err)
	}
	wantAllotment := uint64(sats) * renewalStepMS
	if result.Session.Allotment != wantAllotment || result.Session.Metric != "milliseconds" {
		t.Fatalf("session = %+v, want allotment %d milliseconds", result.Session, wantAllotment)
	}
	if got := ndsctl.count(t, "AUTH "); got != 1 {
		t.Fatalf("ndsctl auth calls = %d, want 1 (the gate must open for a RADIUS grant)", got)
	}

	// Session-Timeout's source of truth: the watermark, not the allotment.
	wantPaidThrough := result.Session.StartTime + int64(wantAllotment/1000)
	if result.PaidThroughUnix != wantPaidThrough {
		t.Fatalf("PaidThroughUnix = %d, want %d", result.PaidThroughUnix, wantPaidThrough)
	}

	// A second token for the same MAC tops up: the watermark grows, the
	// anchor does not move, and no second session appears.
	anchor := result.Session.StartTime
	topUp, err := m.GrantRadiusCredit(renewalMAC, renewalMintURL, "sat", "radius-ref-2", sats)
	if err != nil {
		t.Fatalf("second GrantRadiusCredit: %v", err)
	}
	if topUp.Session.Allotment != 2*wantAllotment || topUp.Session.StartTime != anchor {
		t.Fatalf("top-up moved the anchor or lost allotment: %+v", topUp.Session)
	}
	if topUp.PaidThroughUnix != anchor+int64(2*wantAllotment/1000) {
		t.Fatalf("top-up watermark = %d, want %d", topUp.PaidThroughUnix, anchor+int64(2*wantAllotment/1000))
	}
	if topUp.PaidThroughUnix <= result.PaidThroughUnix {
		t.Fatal("a top-up did not move the paid-through horizon")
	}
}

func TestGrantRadiusCreditBytes(t *testing.T) {
	ndsctl := installRenewalNdsctl(t)
	m, _ := newRenewalMerchant(t, "bytes")

	result, err := m.GrantRadiusCredit(renewalMAC, renewalMintURL, "sat", "radius-ref-bytes", 2)
	if err != nil {
		t.Fatalf("GrantRadiusCredit: %v", err)
	}
	if result.Session.Metric != "bytes" || result.Session.Allotment != 2*renewalStepMS {
		t.Fatalf("session = %+v, want a bytes allotment", result.Session)
	}
	if got := ndsctl.count(t, "AUTH "); got != 1 {
		t.Fatalf("ndsctl auth calls = %d, want 1", got)
	}
}

func TestGrantRadiusCreditUninitialized(t *testing.T) {
	var nilMerchant *Merchant
	if _, err := nilMerchant.GrantRadiusCredit(renewalMAC, renewalMintURL, "sat", "ref", 1); err == nil {
		t.Fatal("nil merchant accepted a RADIUS grant")
	}
	m := &Merchant{}
	if _, err := m.GrantRadiusCredit(renewalMAC, renewalMintURL, "sat", "ref", 1); err == nil {
		t.Fatal("merchant without config accepted a RADIUS grant")
	}
}

func TestGrantRadiusCreditPricingRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mintURL string
		unit    string
		mutate  func(m *Merchant)
	}{
		{name: "unknown mint", mintURL: "https://unknown.mint.example", unit: "sat"},
		{name: "unit mismatch", mintURL: renewalMintURL, unit: "usd"},
		{name: "zero price", mintURL: renewalMintURL, unit: "sat", mutate: func(m *Merchant) {
			m.config.AcceptedMints[0].PricePerStep = 0
		}},
		{name: "unsupported metric", mintURL: renewalMintURL, unit: "sat", mutate: func(m *Merchant) {
			m.config.Metric = "furlongs"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ndsctl := installRenewalNdsctl(t)
			m, _ := newRenewalMerchant(t, "milliseconds")
			if tc.mutate != nil {
				tc.mutate(m)
			}

			if _, err := m.GrantRadiusCredit(renewalMAC, tc.mintURL, tc.unit, "ref", 4); err == nil {
				t.Fatal("a pricing refusal returned no error")
			}
			if got := ndsctl.count(t, "AUTH "); got != 0 {
				t.Fatalf("ndsctl auth calls = %d, want 0 (nothing may be granted on a pricing refusal)", got)
			}
			if _, err := m.GetSession(renewalMAC); err == nil {
				t.Fatal("a pricing refusal created a session")
			}
			m.owedGrantsMu.Lock()
			owed := len(m.owedGrants)
			m.owedGrantsMu.Unlock()
			if owed != 0 {
				t.Fatalf("a pricing refusal recorded %d owed grants; no money moved, so none is owed", owed)
			}
		})
	}
}

// TestGrantRadiusCreditGateFailureRecordsOwedGrant is the #403 discipline on
// the RADIUS path: the token is redeemed, the gate will not open, so the
// caller gets an error (→ Access-Reject, never Accept) AND the entitlement is
// journaled for retry.
func TestGrantRadiusCreditGateFailureRecordsOwedGrant(t *testing.T) {
	ndsctl := installRenewalNdsctl(t)
	m, _ := newRenewalMerchant(t, "milliseconds")
	// Unlisted AND refusing auth: a client NDS already knows is treated as
	// authenticated even when re-auth fails, so both conditions are needed
	// for the gate to genuinely refuse.
	ndsctl.setRegistered(t, false)
	ndsctl.failAuth(t, true)

	const sats = 4
	if _, err := m.GrantRadiusCredit(renewalMAC, renewalMintURL, "sat", "radius-ref-owed", sats); err == nil {
		t.Fatal("a failed gate did not surface an error to the RADIUS layer")
	}
	if _, err := m.GetSession(renewalMAC); err == nil {
		t.Fatal("the failed grant left a live session behind")
	}

	m.owedGrantsMu.Lock()
	rec, ok := m.owedGrants["radius-ref-owed"]
	m.owedGrantsMu.Unlock()
	if !ok {
		t.Fatal("no owed grant was recorded for a paid but ungranted RADIUS redemption")
	}
	if rec.MacAddress != NormalizeMACAddress(renewalMAC) || rec.MintURL != renewalMintURL ||
		rec.AmountSats != sats || rec.Allotment != uint64(sats)*renewalStepMS {
		t.Fatalf("owed grant = %+v", rec)
	}
	if rec.State != owedGrantStateOwed {
		t.Fatalf("owed grant state = %q, want %q", rec.State, owedGrantStateOwed)
	}
	drainOwedGrantMonitors(t, m)
}

// Without a reference the claim cannot be keyed: the seam logs loudly instead
// of inventing one, and no journal entry appears.
func TestGrantRadiusCreditGateFailureWithoutReference(t *testing.T) {
	ndsctl := installRenewalNdsctl(t)
	m, _ := newRenewalMerchant(t, "milliseconds")
	// Unlisted AND refusing auth: a client NDS already knows is treated as
	// authenticated even when re-auth fails, so both conditions are needed
	// for the gate to genuinely refuse.
	ndsctl.setRegistered(t, false)
	ndsctl.failAuth(t, true)

	if _, err := m.GrantRadiusCredit(renewalMAC, renewalMintURL, "sat", "", 4); err == nil {
		t.Fatal("a failed gate did not surface an error")
	}
	m.owedGrantsMu.Lock()
	owed := len(m.owedGrants)
	m.owedGrantsMu.Unlock()
	if owed != 0 {
		t.Fatalf("an unreferenced failure produced %d journal entries, want 0", owed)
	}
}
