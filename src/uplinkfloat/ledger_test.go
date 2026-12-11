package uplinkfloat

import (
	"errors"
	"math"
	"testing"
)

func TestOutstanding(t *testing.T) {
	tests := []struct {
		name     string
		ledger   Ledger
		expected uint64
	}{
		{"nothing issued", Ledger{}, 0},
		{"nothing redeemed", Ledger{Issued: 1000}, 1000},
		{"partly redeemed", Ledger{Issued: 1000, Holdings: 250}, 750},
		{"fully redeemed", Ledger{Issued: 1000, Holdings: 1000}, 0},
		{"holdings above issued saturates to zero", Ledger{Issued: 10, Holdings: 11}, 0},
		{"holdings far above issued saturates to zero", Ledger{Issued: 1, Holdings: math.MaxUint64}, 0},
		{"max issued with no holdings", Ledger{Issued: math.MaxUint64}, math.MaxUint64},
		{"no underflow near max", Ledger{Issued: math.MaxUint64, Holdings: 1}, math.MaxUint64 - 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ledger.Outstanding(); got != tc.expected {
				t.Fatalf("Outstanding() = %d, want %d", got, tc.expected)
			}
		})
	}
}

func TestCoverage(t *testing.T) {
	tests := []struct {
		name     string
		ledger   Ledger
		expected uint64
	}{
		{"empty", Ledger{}, 0},
		{"provider only", Ledger{ProviderBalance: 400}, 400},
		{"holdings only", Ledger{Issued: 100, Holdings: 30}, 30},
		{"both", Ledger{Issued: 100, Holdings: 30, ProviderBalance: 400}, 430},
		{
			"overflow saturates to max",
			Ledger{ProviderBalance: math.MaxUint64, Holdings: 1},
			math.MaxUint64,
		},
		{
			"max plus max saturates to max",
			Ledger{ProviderBalance: math.MaxUint64, Holdings: math.MaxUint64},
			math.MaxUint64,
		},
		{
			"exact max is not an overflow",
			Ledger{ProviderBalance: math.MaxUint64 - 5, Holdings: 5},
			math.MaxUint64,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ledger.Coverage(); got != tc.expected {
				t.Fatalf("Coverage() = %d, want %d", got, tc.expected)
			}
		})
	}
}

func TestRequired(t *testing.T) {
	tests := []struct {
		name     string
		ledger   Ledger
		expected uint64
	}{
		{"empty", Ledger{}, 0},
		{"outstanding plus buffer", Ledger{Issued: 100, Holdings: 40, Policy: Policy{Buffer: 10}}, 70},
		{"buffer only, nothing outstanding", Ledger{Issued: 100, Holdings: 100, Policy: Policy{Buffer: 25}}, 25},
		{"overflow of outstanding plus buffer saturates", Ledger{
			Issued: math.MaxUint64,
			Policy: Policy{Buffer: 1},
		}, math.MaxUint64},
		{"exact max is not an overflow", Ledger{
			Issued: math.MaxUint64 - 1,
			Policy: Policy{Buffer: 1},
		}, math.MaxUint64},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ledger.Required(); got != tc.expected {
				t.Fatalf("Required() = %d, want %d", got, tc.expected)
			}
		})
	}
}

func TestSolvent(t *testing.T) {
	tests := []struct {
		name     string
		ledger   Ledger
		expected bool
	}{
		{
			name:     "empty books are solvent",
			ledger:   Ledger{},
			expected: true,
		},
		{
			name: "zero buffer covered but not over-covered is solvent",
			// I=100, R=50, P=50 -> O=50, C=100, required=50.
			ledger:   Ledger{Issued: 100, Holdings: 50, ProviderBalance: 50},
			expected: true,
		},
		{
			name: "exactly at the buffer edge is solvent",
			// I=100, R=20, P=100 -> O=80, C=120, required=80+40=120.
			ledger:   Ledger{Issued: 100, Holdings: 20, ProviderBalance: 100, Policy: Policy{Buffer: 40}},
			expected: true,
		},
		{
			name: "one unit under the buffer edge is insolvent",
			// Same books, one unit less coverage: C=119 < 120.
			ledger:   Ledger{Issued: 100, Holdings: 20, ProviderBalance: 99, Policy: Policy{Buffer: 40}},
			expected: false,
		},
		{
			name:     "one unit over the buffer edge is solvent",
			ledger:   Ledger{Issued: 100, Holdings: 20, ProviderBalance: 101, Policy: Policy{Buffer: 40}},
			expected: true,
		},
		{
			name: "outstanding equal to coverage with a buffer is insolvent",
			// I=100, R=0, P=100 -> O=100, C=100, required=110.
			ledger:   Ledger{Issued: 100, ProviderBalance: 100, Policy: Policy{Buffer: 10}},
			expected: false,
		},
		{
			name: "positive buffer and empty books is insolvent",
			// required=Buffer, coverage=0.
			ledger:   Ledger{Policy: Policy{Buffer: 1}},
			expected: false,
		},
		{
			name: "holdings alone cover outstanding with no buffer",
			// I=100, R=100 -> O=0, C=100, required=0.
			ledger:   Ledger{Issued: 100, Holdings: 100},
			expected: true,
		},
		{
			name: "holdings above issued is still evaluated at the saturation edge",
			// Illegal state: Validate rejects it, and Solvent must not claim
			// insolvency for a bookkeeping bug it cannot interpret.
			ledger:   Ledger{Issued: 10, Holdings: 11},
			expected: true,
		},
		{
			name: "saturated coverage covers a saturated requirement",
			ledger: Ledger{
				Issued:          math.MaxUint64,
				ProviderBalance: math.MaxUint64,
				Policy:          Policy{Buffer: 1},
			},
			expected: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ledger.Solvent(); got != tc.expected {
				t.Fatalf("Solvent() = %v, want %v", got, tc.expected)
			}
		})
	}
}

func TestTopUpNeeded(t *testing.T) {
	tests := []struct {
		name          string
		ledger        Ledger
		targetPeriods uint64
		perPeriodCost uint64
		expected      uint64
	}{
		{
			name:     "empty books need nothing",
			ledger:   Ledger{},
			expected: 0,
		},
		{
			name: "already covered returns zero, not a negative",
			// O=50, C=200, buffer=10 -> solvency satisfied with headroom.
			ledger:        Ledger{Issued: 100, Holdings: 50, ProviderBalance: 150, Policy: Policy{Buffer: 10}},
			targetPeriods: 1,
			perPeriodCost: 10,
			expected:      0,
		},
		{
			name: "solvency deficit drives the top-up",
			// I=1000, R=0, P=0 -> O=1000, C=0, buffer=100 -> need 1100.
			// Horizon 10*10=100 needs 100 provider, less than 1100.
			ledger:        Ledger{Issued: 1000, Policy: Policy{Buffer: 100}},
			targetPeriods: 10,
			perPeriodCost: 10,
			expected:      1100,
		},
		{
			name: "forward commitment drives the top-up",
			// I=100, R=100, P=0 -> O=0, C=100, buffer=0 -> solvency need 0.
			// Horizon 30*50=1500 needs 1500 provider.
			ledger:        Ledger{Issued: 100, Holdings: 100},
			targetPeriods: 30,
			perPeriodCost: 50,
			expected:      1500,
		},
		{
			name: "both terms netted against existing provider balance",
			// I=1000, R=400, P=200, buffer=100 -> O=600, C=600, required=700
			// -> solvency need 100. Horizon 5*100=500 -> provider need 300.
			ledger:        Ledger{Issued: 1000, Holdings: 400, ProviderBalance: 200, Policy: Policy{Buffer: 100}},
			targetPeriods: 5,
			perPeriodCost: 100,
			expected:      300,
		},
		{
			name: "equal terms do not double count",
			// Solvency need and provider need both exactly 500.
			// I=1000, R=0, P=0, buffer=500 -> need 1500; horizon 5*100=500 -> 500.
			ledger:        Ledger{Issued: 500, Policy: Policy{Buffer: 0}},
			targetPeriods: 5,
			perPeriodCost: 100,
			expected:      500,
		},
		{
			name:          "zero periods means no forward commitment",
			ledger:        Ledger{Issued: 500},
			targetPeriods: 0,
			perPeriodCost: 1000,
			expected:      500,
		},
		{
			name:          "zero per-period cost means no forward commitment",
			ledger:        Ledger{Issued: 500},
			targetPeriods: 1000,
			perPeriodCost: 0,
			expected:      500,
		},
		{
			name:          "period product saturates instead of wrapping",
			ledger:        Ledger{},
			targetPeriods: math.MaxUint64,
			perPeriodCost: 2,
			expected:      math.MaxUint64,
		},
		{
			name:          "max time max cost saturates",
			ledger:        Ledger{},
			targetPeriods: math.MaxUint64,
			perPeriodCost: math.MaxUint64,
			expected:      math.MaxUint64,
		},
		{
			name:          "provider balance offsets a saturated product only as far as it goes",
			ledger:        Ledger{ProviderBalance: 1},
			targetPeriods: math.MaxUint64,
			perPeriodCost: 2,
			expected:      math.MaxUint64 - 1,
		},
		{
			name: "a saturated requirement one unit above coverage needs one unit",
			// Outstanding=max and Buffer=1 saturate Required to max, so the
			// top-up is measured against max, not against max+1.
			ledger: Ledger{
				Issued:          math.MaxUint64,
				ProviderBalance: math.MaxUint64 - 1,
				Policy:          Policy{Buffer: 1},
			},
			expected: 1,
		},
		{
			name: "coverage at the saturated requirement needs nothing",
			ledger: Ledger{
				Issued:          math.MaxUint64,
				ProviderBalance: math.MaxUint64,
				Policy:          Policy{Buffer: 1},
			},
			expected: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.ledger.TopUpNeeded(tc.targetPeriods, tc.perPeriodCost)
			if got != tc.expected {
				t.Fatalf("TopUpNeeded(%d, %d) = %d, want %d",
					tc.targetPeriods, tc.perPeriodCost, got, tc.expected)
			}
		})
	}
}

func TestTopUpNeededResultActuallySatisfiesBothConditions(t *testing.T) {
	// Property: after adding exactly TopUpNeeded to the provider balance, both
	// the solvency test and the forward commitment hold. This is the claim the
	// arithmetic exists to support, so it is checked rather than asserted in
	// prose.
	ledgers := []Ledger{
		{},
		{Issued: 1000},
		{Issued: 1000, Holdings: 400},
		{Issued: 1000, Holdings: 400, ProviderBalance: 200, Policy: Policy{Buffer: 100}},
		{Issued: 10, Holdings: 10, ProviderBalance: 5, Policy: Policy{Buffer: 50}},
	}
	horizons := [][2]uint64{{0, 0}, {1, 1}, {5, 100}, {30, 50}, {1000, 7}}

	for _, l := range ledgers {
		for _, h := range horizons {
			need := l.TopUpNeeded(h[0], h[1])
			after := l
			after.ProviderBalance = addSat(l.ProviderBalance, need)
			if !after.Solvent() {
				t.Fatalf("%+v after top-up of %d is still insolvent (%+v)", l, need, after)
			}
			if after.ProviderBalance < mulSat(h[0], h[1]) {
				t.Fatalf("%+v after top-up of %d does not cover horizon %v (provider %d)",
					l, need, h, after.ProviderBalance)
			}
		}
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name      string
		ledger    Ledger
		wantErr   bool
		wantIs    error
		wantField string
	}{
		{
			name:   "empty books are legal",
			ledger: Ledger{},
		},
		{
			name:   "holdings equal to issued is legal",
			ledger: Ledger{Issued: 100, Holdings: 100, ProviderBalance: 1},
		},
		{
			name:   "max legal values are legal",
			ledger: Ledger{Issued: math.MaxUint64, Holdings: 1, ProviderBalance: math.MaxUint64 - 1},
		},
		{
			name:      "holdings above issued is rejected",
			ledger:    Ledger{Issued: 99, Holdings: 100},
			wantErr:   true,
			wantIs:    ErrHoldingsExceedIssued,
			wantField: "holdings",
		},
		{
			name:      "holdings above issued is rejected even with no issuance at all",
			ledger:    Ledger{Holdings: 1},
			wantErr:   true,
			wantIs:    ErrHoldingsExceedIssued,
			wantField: "holdings",
		},
		{
			name:      "coverage overflow is rejected, not saturated",
			ledger:    Ledger{Issued: 1, Holdings: 1, ProviderBalance: math.MaxUint64},
			wantErr:   true,
			wantIs:    ErrCoverageOverflow,
			wantField: "provider_balance",
		},
		{
			name:      "coverage overflow and holdings above issued reports the holdings bug first",
			ledger:    Ledger{Issued: 1, Holdings: math.MaxUint64, ProviderBalance: 1},
			wantErr:   true,
			wantIs:    ErrHoldingsExceedIssued,
			wantField: "holdings",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.ledger.Validate()
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			if !errors.Is(err, tc.wantIs) {
				t.Fatalf("Validate() = %v, want errors.Is %v", err, tc.wantIs)
			}
			var ise *IllegalStateError
			if !errors.As(err, &ise) {
				t.Fatalf("Validate() = %T, want *IllegalStateError", err)
			}
			if ise.Field != tc.wantField {
				t.Fatalf("IllegalStateError.Field = %q, want %q", ise.Field, tc.wantField)
			}
			if ise.Error() == "" {
				t.Fatal("IllegalStateError.Error() is empty")
			}
		})
	}
}

func TestOverflowErrorNamesTheOperandsThatOverflowed(t *testing.T) {
	// The message must let an operator see WHICH two numbers overflowed. A
	// placeholder such as max/max is worse than useless: it names no input, and
	// an operator cannot tell which field to look at.
	err := Ledger{Issued: 10, Holdings: 7, ProviderBalance: math.MaxUint64 - 3}.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want an overflow error")
	}
	var ise *IllegalStateError
	if !errors.As(err, &ise) {
		t.Fatalf("error is %T, want *IllegalStateError", err)
	}
	if ise.Value != math.MaxUint64-3 || ise.Bound != 7 {
		t.Fatalf("IllegalStateError carries Value=%d Bound=%d, want the operands %d and 7",
			ise.Value, ise.Bound, uint64(math.MaxUint64-3))
	}
	msg := err.Error()
	for _, want := range []string{"provider_balance", "holdings", "7"} {
		if !contains(msg, want) {
			t.Fatalf("error message %q does not contain %q", msg, want)
		}
	}
}

func TestIllegalStateErrorMessageNamesTheValues(t *testing.T) {
	err := Ledger{Issued: 7, Holdings: 9}.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want an error")
	}
	var ise *IllegalStateError
	if !errors.As(err, &ise) {
		t.Fatalf("error is %T, want *IllegalStateError", err)
	}
	if ise.Value != 9 || ise.Bound != 7 {
		t.Fatalf("IllegalStateError carries Value=%d Bound=%d, want 9 and 7", ise.Value, ise.Bound)
	}
	msg := err.Error()
	for _, want := range []string{"holdings", "issued", "9", "7", ErrHoldingsExceedIssued.Error()} {
		if !contains(msg, want) {
			t.Fatalf("error message %q does not contain %q", msg, want)
		}
	}
}

func TestReport(t *testing.T) {
	tests := []struct {
		name      string
		ledger    Ledger
		expected  Report
		wantError bool
	}{
		{
			name:   "plain report states a lower bound with unknown drift",
			ledger: Ledger{Issued: 1000, Holdings: 400, ProviderBalance: 500, Unit: "sat", Policy: Policy{Buffer: 50}},
			expected: Report{
				Unit:            "sat",
				Issued:          1000,
				Holdings:        400,
				ProviderBalance: 500,
				Outstanding:     600,
				Coverage:        900,
				Required:        650,
				Buffer:          50,
				Solvent:         true,
				LowerBound:      true,
				Drift:           0,
				Observed:        false,
			},
		},
		{
			name:   "insolvent snapshot is still reported",
			ledger: Ledger{Issued: 1000, ProviderBalance: 100},
			expected: Report{
				Issued:          1000,
				ProviderBalance: 100,
				Outstanding:     1000,
				Coverage:        100,
				Required:        1000,
				Solvent:         false,
				LowerBound:      true,
			},
		},
		{
			name:      "illegal state is refused instead of reported",
			ledger:    Ledger{Issued: 1, Holdings: 2},
			wantError: true,
		},
		{
			name:      "coverage overflow is refused instead of reported",
			ledger:    Ledger{ProviderBalance: math.MaxUint64, Holdings: 1},
			wantError: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.ledger.Report()
			if tc.wantError {
				if err == nil {
					t.Fatalf("Report() = %+v, nil; want an error", got)
				}
				if got != (Report{}) {
					t.Fatalf("Report() returned a zero-value report alongside the error: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Report() error = %v", err)
			}
			if got != tc.expected {
				t.Fatalf("Report() = %+v, want %+v", got, tc.expected)
			}
		})
	}
}

func TestReportAgainst(t *testing.T) {
	base := Ledger{Issued: 1000, Holdings: 400, ProviderBalance: 500, Unit: "sat", Policy: Policy{Buffer: 50}}

	tests := []struct {
		name          string
		ledger        Ledger
		observed      uint64
		wantDrift     int64
		wantLower     bool
		wantObserved  bool
		wantHoldings  uint64
		wantCoverage  uint64
		wantNoErrOnly bool
	}{
		{
			name:         "observed below counted: the local count is long, so it is not a lower bound",
			ledger:       base,
			observed:     300,
			wantDrift:    100,
			wantLower:    false,
			wantObserved: true,
			wantHoldings: 400,
			wantCoverage: 900,
		},
		{
			name:         "observed above counted: the local count is short, still a lower bound",
			ledger:       base,
			observed:     700,
			wantDrift:    -300,
			wantLower:    true,
			wantObserved: true,
			wantHoldings: 400,
			wantCoverage: 900,
		},
		{
			name:         "observed equals counted: still a lower bound",
			ledger:       base,
			observed:     400,
			wantDrift:    0,
			wantLower:    true,
			wantObserved: true,
			wantHoldings: 400,
			wantCoverage: 900,
		},
		{
			name:         "observed zero means the whole count is unrecognised",
			ledger:       base,
			observed:     0,
			wantDrift:    400,
			wantLower:    false,
			wantObserved: true,
			wantHoldings: 400,
			wantCoverage: 900,
		},
		{
			name:         "drift saturates at the int64 end",
			ledger:       Ledger{Issued: math.MaxUint64, Holdings: math.MaxUint64},
			observed:     0,
			wantDrift:    math.MaxInt64,
			wantLower:    false,
			wantObserved: true,
			wantHoldings: math.MaxUint64,
			wantCoverage: math.MaxUint64,
		},
		{
			name:         "negative drift saturates at the int64 end",
			ledger:       Ledger{},
			observed:     math.MaxUint64,
			wantDrift:    math.MinInt64,
			wantLower:    true,
			wantObserved: true,
			wantHoldings: 0,
			wantCoverage: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.ledger.ReportAgainst(tc.observed)
			if err != nil {
				t.Fatalf("ReportAgainst() error = %v", err)
			}
			if got.Drift != tc.wantDrift {
				t.Fatalf("Drift = %d, want %d", got.Drift, tc.wantDrift)
			}
			if got.LowerBound != tc.wantLower {
				t.Fatalf("LowerBound = %v, want %v", got.LowerBound, tc.wantLower)
			}
			if got.Observed != tc.wantObserved {
				t.Fatalf("Observed = %v, want %v", got.Observed, tc.wantObserved)
			}
			// The local count must never be rewritten to the observed figure.
			if got.Holdings != tc.wantHoldings {
				t.Fatalf("Holdings = %d, want the local count %d unchanged", got.Holdings, tc.wantHoldings)
			}
			if got.Coverage != tc.wantCoverage {
				t.Fatalf("Coverage = %d, want %d", got.Coverage, tc.wantCoverage)
			}
		})
	}
}

func TestReportAgainstRefusesIllegalState(t *testing.T) {
	if _, err := (Ledger{Issued: 1, Holdings: 2}).ReportAgainst(2); err == nil {
		t.Fatal("ReportAgainst() = nil error for an illegal snapshot")
	} else if !errors.Is(err, ErrHoldingsExceedIssued) {
		t.Fatalf("ReportAgainst() error = %v, want ErrHoldingsExceedIssued", err)
	}
}

func TestDriftOf(t *testing.T) {
	tests := []struct {
		name     string
		counted  uint64
		observed uint64
		expected int64
	}{
		{"equal", 10, 10, 0},
		{"counted long", 10, 9, 1},
		{"counted short", 9, 10, -1},
		{"both max", math.MaxUint64, math.MaxUint64, 0},
		{"max against zero saturates high", math.MaxUint64, 0, math.MaxInt64},
		{"zero against max saturates low", 0, math.MaxUint64, math.MinInt64},
		{"max against max-1 is one", math.MaxUint64, math.MaxUint64 - 1, 1},
		{"max-1 against max is minus one", math.MaxUint64 - 1, math.MaxUint64, -1},
		{"one over the int64 ceiling saturates high", uint64(math.MaxInt64) + 2, 0, math.MaxInt64},
		{"exactly the int64 ceiling is representable", uint64(math.MaxInt64), 0, math.MaxInt64},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := driftOf(tc.counted, tc.observed); got != tc.expected {
				t.Fatalf("driftOf(%d, %d) = %d, want %d", tc.counted, tc.observed, got, tc.expected)
			}
		})
	}
}

func TestSaturatingHelpers(t *testing.T) {
	if got := subSat(5, 5); got != 0 {
		t.Fatalf("subSat(5, 5) = %d, want 0", got)
	}
	if got := subSat(5, 6); got != 0 {
		t.Fatalf("subSat(5, 6) = %d, want 0", got)
	}
	if got := subSat(6, 5); got != 1 {
		t.Fatalf("subSat(6, 5) = %d, want 1", got)
	}
	if got := subSat(0, 0); got != 0 {
		t.Fatalf("subSat(0, 0) = %d, want 0", got)
	}
	if got := mulSat(3, 4); got != 12 {
		t.Fatalf("mulSat(3, 4) = %d, want 12", got)
	}
	if got := mulSat(0, math.MaxUint64); got != 0 {
		t.Fatalf("mulSat(0, max) = %d, want 0", got)
	}
	if got := mulSat(math.MaxUint64, math.MaxUint64); got != math.MaxUint64 {
		t.Fatalf("mulSat(max, max) = %d, want saturation", got)
	}
	if got := mulSat(1<<32, 1<<32); got != math.MaxUint64 {
		t.Fatalf("mulSat(2^32, 2^32) = %d, want saturation", got)
	}
	if got := mulSat(1<<31, 1<<32); got != 1<<63 {
		t.Fatalf("mulSat(2^31, 2^32) = %d, want 2^63", got)
	}
	if got := max64(1, 2); got != 2 {
		t.Fatalf("max64(1, 2) = %d, want 2", got)
	}
	if got := max64(2, 1); got != 2 {
		t.Fatalf("max64(2, 1) = %d, want 2", got)
	}
	if got := max64(2, 2); got != 2 {
		t.Fatalf("max64(2, 2) = %d, want 2", got)
	}
}

// addSat is a test-only saturating add so the property test can model "add
// exactly the top-up" without wrapping.
func addSat(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return needle == ""
}
