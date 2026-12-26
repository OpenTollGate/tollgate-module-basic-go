package bootstrap

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func goodOffer() Offer {
	return Offer{PackageID: "1h", PriceSat: 100, Unit: "sat", MintURL: "https://mint.test", Methods: []string{"cashu"}}
}

func bounds() Bounds {
	return Bounds{MintURL: "https://mint.test", Unit: "sat", MaxFeeSat: 5, MinNetSat: 100, MaxPriceSat: 1000}
}

// A first token must never be credited before the upstream has redeemed it.
func TestNoCreditBeforeSettlement(t *testing.T) {
	r := Record{Digest: "d", Package: "1h", PriceSat: 100, Stage: StageQuote}
	if _, err := Grant(r); !errors.Is(err, ErrNoCreditYet) {
		t.Fatalf("credited at quote stage: %v", err)
	}
	q, err := CheckOffer(goodOffer(), bounds())
	if err != nil {
		t.Fatal(err)
	}
	r.Package, r.PriceSat = q.PackageID, q.PriceSat
	r, tok, err := Forward(r, []byte("proof-bytes"), bounds(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Stage != StageForwarded || len(tok) == 0 {
		t.Fatalf("forward failed: %+v", r)
	}
	if _, err := Grant(r); !errors.Is(err, ErrNoCreditYet) {
		t.Fatalf("credited before settlement: %v", err)
	}
	r, err = Settle(r, t0)
	if err != nil {
		t.Fatal(err)
	}
	r, err = Grant(r)
	if err != nil {
		t.Fatal(err)
	}
	if r.Credits != 1 || r.Stage != StageCredited {
		t.Fatalf("credit not applied once: %+v", r)
	}
}

// Replay must not grant a second credit.
func TestReplayDoesNotCreditTwice(t *testing.T) {
	r := Record{Digest: "d", Package: "1h", PriceSat: 100, Stage: StageSettled}
	r, err := Grant(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Grant(r); !errors.Is(err, ErrAlreadyCredited) {
		t.Fatalf("second credit allowed: %v", err)
	}
	// And a settled record that already carries credits must not be re-credited.
	odd := Record{Stage: StageSettled, Credits: 1}
	if _, err := Grant(odd); !errors.Is(err, ErrAlreadyCredited) {
		t.Fatalf("settled record with credits credited again: %v", err)
	}
}

// The token must be forwarded byte-for-byte: no split, no swap, no margin.
func TestForwardPassesTokenUnchanged(t *testing.T) {
	original := []byte(`{"mint":"https://mint.test","proofs":[{"amount":100,"secret":"abc"}]}`)
	r := Record{Digest: "d", Package: "1h", PriceSat: 100, Stage: StageQuote}
	_, got, err := Forward(r, original, bounds(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("token was transformed:\n got %q\nwant %q", got, original)
	}
}

func TestForwardRefusesExpensivePackage(t *testing.T) {
	r := Record{Digest: "d", Package: "1h", PriceSat: 5000, Stage: StageQuote}
	if _, _, err := Forward(r, []byte("t"), bounds(), t0); !errors.Is(err, ErrBounds) {
		t.Fatalf("overpriced package forwarded: %v", err)
	}
}

func TestForwardRefusesEmptyTokenAndWrongStage(t *testing.T) {
	r := Record{Digest: "d", Package: "1h", PriceSat: 100, Stage: StageQuote}
	if _, _, err := Forward(r, nil, bounds(), t0); err == nil {
		t.Fatal("empty token forwarded")
	}
	r.Stage = StageSettled
	if _, _, err := Forward(r, []byte("t"), bounds(), t0); err == nil {
		t.Fatal("forwarded from a settled stage")
	}
}

// Bounds are checked before anything moves.
func TestCheckOfferBounds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mut   func(*Offer)
		b     Bounds
		wantE error
	}{
		{"ok", func(*Offer) {}, bounds(), nil},
		{"price over max", func(o *Offer) { o.PriceSat = 5000 }, bounds(), ErrBounds},
		{"zero price", func(o *Offer) { o.PriceSat = 0 }, bounds(), ErrBounds},
		{"wrong unit", func(o *Offer) { o.Unit = "msat" }, bounds(), ErrBounds},
		{"wrong mint", func(o *Offer) { o.MintURL = "https://other.test" }, bounds(), ErrBounds},
		{"no cashu", func(o *Offer) { o.Methods = []string{"bolt11"} }, bounds(), ErrNoCashu},
		{"no package id", func(o *Offer) { o.PackageID = "" }, bounds(), ErrBounds},
		{"empty methods is allowed", func(o *Offer) { o.Methods = nil }, bounds(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := goodOffer()
			tc.mut(&o)
			_, err := CheckOffer(o, tc.b)
			if tc.wantE == nil {
				if err != nil {
					t.Fatalf("unexpected: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantE) {
				t.Fatalf("err = %v, want %v", err, tc.wantE)
			}
		})
	}
}

// A double spend attempt is caught by the stage machine: a token already
// forwarded cannot be forwarded again from the same record.
func TestDoubleSpendBlockedByStage(t *testing.T) {
	r := Record{Digest: "d", Package: "1h", PriceSat: 100, Stage: StageQuote}
	r, _, err := Forward(r, []byte("t"), bounds(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Forward(r, []byte("t"), bounds(), t0); err == nil {
		t.Fatal("same token forwarded twice")
	}
}

// A crash after forwarding leaves the record unreconciled: no credit, and the
// stage must not permit a fresh forward.
func TestCrashAfterForwardGrantsNothing(t *testing.T) {
	r := Record{Digest: "d", Package: "1h", PriceSat: 100, Stage: StageForwarded}
	if _, err := Grant(r); !errors.Is(err, ErrNoCreditYet) {
		t.Fatalf("credit after a crash: %v", err)
	}
	if _, _, err := Forward(r, []byte("t"), bounds(), t0); err == nil {
		t.Fatal("forward retried after a crash")
	}
}

// Settling twice is idempotent; it must not reset Credits.
func TestSettleIsIdempotentAndPreservesCredits(t *testing.T) {
	r := Record{Stage: StageForwarded}
	r, err := Settle(r, t0)
	if err != nil {
		t.Fatal(err)
	}
	r, err = Grant(r)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Settle(r, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if again.Credits != 1 || again.Stage != StageCredited {
		t.Fatalf("settle disturbed credit: %+v", again)
	}
}

// A timeout upstream is not a settlement.
func TestSettleRequiresForward(t *testing.T) {
	if _, err := Settle(Record{Stage: StageQuote}, t0); err == nil {
		t.Fatal("quote stage settled")
	}
	if _, err := Settle(Record{Stage: StageFailed}, t0); err == nil {
		t.Fatal("failed stage settled")
	}
}
