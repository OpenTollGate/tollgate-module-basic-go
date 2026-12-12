package uplinkfloat

import (
	"errors"
	"math"
	"testing"
)

func TestRequiredOverflowRejected(t *testing.T) {
	for _, holdings := range []uint64{0, 7} {
		l := Ledger{Liabilities: math.MaxUint64 - holdings, Holdings: holdings, ProviderBalance: math.MaxUint64 - holdings, Policy: Policy{Buffer: holdings + 1}}
		err := l.Validate()
		if !errors.Is(err, ErrRequiredOverflow) {
			t.Errorf("Validate error = %v", err)
		}
		var state *IllegalStateError
		if !errors.As(err, &state) {
			t.Errorf("Validate() = %v, want typed required overflow", err)
		} else if state.Field != "outstanding" || state.Operand != "buffer" || state.Value != math.MaxUint64-holdings || state.Bound != holdings+1 {
			t.Errorf("wrong operands: %+v", state)
		}
		if l.Solvent() {
			t.Error("overflowing requirement must not be solvent")
		}
		if _, err := l.Report(); !errors.Is(err, ErrRequiredOverflow) {
			t.Errorf("Report error = %v", err)
		}
		if _, err := l.ReportAgainst(holdings); !errors.Is(err, ErrRequiredOverflow) {
			t.Errorf("ReportAgainst error = %v", err)
		}
	}
}

func TestSolventRejectsInvalidCoverage(t *testing.T) {
	if (Ledger{Liabilities: 1, Holdings: 1, ProviderBalance: math.MaxUint64}).Solvent() {
		t.Fatal("invalid coverage must fail closed")
	}
}

func TestRequiredExactBoundary(t *testing.T) {
	for _, holdings := range []uint64{0, 7} {
		l := Ledger{Liabilities: math.MaxUint64 - 1 - holdings, Holdings: holdings, ProviderBalance: math.MaxUint64 - holdings, Policy: Policy{Buffer: holdings + 1}}
		if err := l.Validate(); err != nil {
			t.Fatal(err)
		}
		if l.Required() != math.MaxUint64 || !l.Solvent() {
			t.Fatal("exact boundary must remain solvent")
		}
		if _, err := l.Report(); err != nil {
			t.Fatal(err)
		}
		if _, err := l.ReportAgainst(holdings); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTopUpNeededChecked(t *testing.T) {
	type checked interface {
		TopUpNeededChecked(uint64, uint64) (uint64, error)
	}
	cases := []struct {
		l                   Ledger
		periods, cost, want uint64
	}{
		{Ledger{Liabilities: math.MaxUint64, ProviderBalance: math.MaxUint64, Policy: Policy{Buffer: 1}}, 0, 0, 0},
		{Ledger{Liabilities: 1, Holdings: 2}, 0, 0, 0},
		{Ledger{Liabilities: 1, Holdings: 1, ProviderBalance: math.MaxUint64}, 0, 0, 0},
		{Ledger{Liabilities: math.MaxUint64 - 1, ProviderBalance: math.MaxUint64, Policy: Policy{Buffer: 1}}, 0, 0, 0},
		{Ledger{Liabilities: 100, ProviderBalance: 100}, 1, 100, 0}, // Snapshot + horizon, not post-spend solvency.
		{Ledger{Liabilities: 100}, 1, 50, 100},
		{Ledger{}, 3, 50, 150},
	}
	for _, tc := range cases {
		var c checked = tc.l
		got, err := c.TopUpNeededChecked(tc.periods, tc.cost)
		if (err != nil) != (tc.l.Validate() != nil) {
			t.Fatalf("checked error = %v, validation = %v", err, tc.l.Validate())
		}
		if err != nil && !errors.Is(err, tc.l.Validate().(*IllegalStateError).Err) {
			t.Fatalf("wrong validation error: %v", err)
		}
		if got != tc.want {
			t.Fatalf("top-up = %d, want %d", got, tc.want)
		}
	}
}
