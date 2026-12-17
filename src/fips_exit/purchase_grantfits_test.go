package fips_exit

// checkGrantFits duplicates the three grant checks Redeem makes before it
// consumes the nonce. The duplication is deliberate -- it lets the listener
// refuse before asking a buyer for money -- but a duplicate that silently drifts
// from its source is a bug waiting to happen: a check added to Redeem and not to
// checkGrantFits would mean the exit charges for a purchase it then refuses.
//
// This test pins the two together by driving both with the same inputs and
// requiring the same verdict. It is the reason the copy is safe to keep.

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// TestCheckGrantFitsAgreesWithRedeem is the equivalence test. For every way the
// three checks can fail, checkGrantFits must refuse, and Redeem must refuse with
// the same sentinel error -- so a caller cannot tell which one answered.
func TestCheckGrantFitsAgreesWithRedeem(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	claim, source, buyer := redeemFixture(t, now)
	goodExpiry := claim.Challenge.ExpiresAt

	otherKey := buyer
	otherKey[0] ^= 0xff

	cases := []struct {
		name    string
		req     GrantRequest
		wantErr error
	}{
		{
			name: "fits",
			req: GrantRequest{
				Key: buyer, Mode: claim.Challenge.Mode,
				GrantedAt: now, ExpiresAt: goodExpiry,
				// Grant refuses a byte-billed grant with no budget, and it does so
				// AFTER Redeem has consumed the nonce. The listener always sets a
				// budget before calling Redeem, so this is only reachable by a
				// direct caller -- see TestGrantRejectsAnEmptyBudgetAfterBurningTheNonce.
				ByteBudget: 1 << 20,
			},
			wantErr: nil,
		},
		{
			name: "key is not the claim buyer",
			req: GrantRequest{
				Key: otherKey, Mode: claim.Challenge.Mode,
				GrantedAt: now, ExpiresAt: goodExpiry,
			},
			wantErr: ErrGrantKeyMismatch,
		},
		{
			name: "mode differs",
			req: GrantRequest{
				Key: buyer, Mode: BillingTime,
				GrantedAt: now, ExpiresAt: goodExpiry,
			},
			wantErr: ErrGrantModeMismatch,
		},
		{
			name: "window exceeds the challenge",
			req: GrantRequest{
				Key: buyer, Mode: claim.Challenge.Mode,
				GrantedAt: now, ExpiresAt: goodExpiry.Add(time.Hour),
			},
			wantErr: ErrGrantBeyondChallenge,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// checkGrantFits, on its own.
			gotFast := checkGrantFits(claim, tc.req)

			// Redeem, with a fresh cache so a repeat run is not a replay.
			_, gotRedeem := Redeem(State{}, now, source, claim, NewNonceCache(8, now), tc.req)

			for _, pair := range []struct {
				label string
				err   error
			}{{"checkGrantFits", gotFast}, {"Redeem", gotRedeem}} {
				if tc.wantErr == nil {
					if pair.err != nil {
						t.Fatalf("%s refused a valid grant: %v", pair.label, pair.err)
					}
					continue
				}
				if !errors.Is(pair.err, tc.wantErr) {
					t.Fatalf("%s error = %v, want %v", pair.label, pair.err, tc.wantErr)
				}
			}
		})
	}
}

// TestCheckGrantFitsNeverConsumesTheNonce is the property that makes the
// duplication worth having: the pre-payment check must be free to call twice.
func TestCheckGrantFitsNeverConsumesTheNonce(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	claim, _, buyer := redeemFixture(t, now)
	req := GrantRequest{
		Key: buyer, Mode: claim.Challenge.Mode,
		GrantedAt: now, ExpiresAt: claim.Challenge.ExpiresAt,
		ByteBudget: 1 << 20,
	}

	for i := 0; i < 3; i++ {
		if err := checkGrantFits(claim, req); err != nil {
			t.Fatalf("call %d refused a valid grant: %v", i+1, err)
		}
	}
	// The proof that nothing was consumed: Redeem can still use the nonce.
	if _, err := Redeem(State{}, now, mustSource(t, claim, buyer), claim, NewNonceCache(8, now), req); err != nil {
		t.Fatalf("the nonce was consumed by a check that must not touch it: %v", err)
	}
}

// mustSource derives the observed address the claim was signed for, so Redeem's
// binding check passes. It keeps the test from hard-coding an address that would
// silently stop matching if redeemFixture changed.
func mustSource(t *testing.T, claim Claim, buyer PeerKey) netip.Addr {
	t.Helper()
	outer, _ := Derive([32]byte(claim.Buyer))
	if claim.Buyer != buyer {
		t.Fatalf("claim buyer %s is not the fixture buyer %s", claim.Buyer.Hex(), buyer.Hex())
	}
	return outer
}

// TestGrantRejectsAnEmptyBudgetAfterBurningTheNonce records a pre-existing order
// in Redeem that this change did NOT introduce: for a byte-billed claim, Redeem
// consumes the nonce via cache.Use and only then calls Grant, which refuses a
// zero budget. A direct caller therefore loses its nonce on a grant that was
// never recorded.
//
// It is harmless on the purchase path because the listener always sets a budget
// before calling Redeem. It is written down here rather than fixed because it is
// somebody else's ordering decision: moving the budget check above cache.Use
// changes Redeem's contract, and the listener does not need it.
func TestGrantRejectsAnEmptyBudgetAfterBurningTheNonce(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	claim, source, buyer := redeemFixture(t, now)
	cache := NewNonceCache(8, now)

	req := GrantRequest{
		Key: buyer, Mode: claim.Challenge.Mode,
		GrantedAt: now, ExpiresAt: claim.Challenge.ExpiresAt,
		// ByteBudget deliberately zero.
	}
	_, err := Redeem(State{}, now, source, claim, cache, req)
	if err == nil {
		t.Fatal("Redeem accepted a byte-billed grant with no budget")
	}
	if !strings.Contains(err.Error(), "no budget") {
		t.Fatalf("Redeem refused for the wrong reason: %v", err)
	}

	// The nonce is now spent: a retry with a valid budget fails as a replay.
	if err := cache.Use(claim.Challenge.Nonce, claim.Challenge.ExpiresAt, now); err == nil {
		t.Fatal("the nonce survived a refused grant, so this ordering is not the one documented above")
	}
}
