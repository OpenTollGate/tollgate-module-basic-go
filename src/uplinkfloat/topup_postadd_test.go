package uplinkfloat

import (
	"errors"
	"math"
	"math/big"
	"math/rand"
	"testing"
)

func TestTopUpCheckedFundedCoverageOverflow(t *testing.T) {
	for _, provider := range []uint64{0, 1, math.MaxUint64 - 1} {
		l := Ledger{Issued: 1, Holdings: 1, ProviderBalance: provider}
		amount, err := l.TopUpNeededChecked(1, math.MaxUint64)
		var state *IllegalStateError
		if amount != 0 || !errors.Is(err, ErrCoverageOverflow) || !errors.As(err, &state) {
			t.Fatalf("provider=%d: amount=%d error=%v; want zero and typed coverage overflow", provider, amount, err)
		}
		if state.Field != "provider_balance" || state.Value != math.MaxUint64 || state.Operand != "holdings" || state.Bound != 1 {
			t.Fatalf("wrong funded snapshot operands: %+v", state)
		}
	}
}

func TestTopUpCheckedFundedBoundary(t *testing.T) {
	for _, provider := range []uint64{0, 1, math.MaxUint64 - 1} {
		l := Ledger{Issued: 1, Holdings: 1, ProviderBalance: provider}
		amount, err := l.TopUpNeededChecked(1, math.MaxUint64-1)
		if err != nil || amount != math.MaxUint64-1-provider {
			t.Fatalf("provider=%d: amount=%d error=%v", provider, amount, err)
		}
		l.ProviderBalance += amount
		if l.Validate() != nil || !l.Solvent() || l.Coverage() != math.MaxUint64 {
			t.Fatalf("invalid boundary: %+v", l)
		}
	}
	amount, err := (Ledger{}).TopUpNeededChecked(math.MaxUint64, 2)
	if err != nil || amount != math.MaxUint64 {
		t.Fatalf("saturated horizon: amount=%d error=%v", amount, err)
	}
}

// Use independent arbitrary-precision arithmetic, not the implementation's
// saturated accessors, to check both successful recommendations and refusals.
func TestTopUpCheckedFundedProperties(t *testing.T) {
	max := new(big.Int).SetUint64(math.MaxUint64)
	check := func(l Ledger, periods, cost uint64) {
		t.Helper()
		horizon := new(big.Int).Mul(new(big.Int).SetUint64(periods), new(big.Int).SetUint64(cost))
		if horizon.Cmp(max) > 0 {
			horizon.Set(max)
		}
		required := new(big.Int).Add(new(big.Int).SetUint64(l.Issued-l.Holdings), new(big.Int).SetUint64(l.Policy.Buffer))
		providerNeeded := new(big.Int).Sub(required, new(big.Int).SetUint64(l.Holdings))
		if providerNeeded.Cmp(horizon) < 0 {
			providerNeeded.Set(horizon)
		}
		if providerNeeded.Cmp(new(big.Int).SetUint64(l.ProviderBalance)) < 0 {
			providerNeeded.SetUint64(l.ProviderBalance)
		}
		possible := new(big.Int).Add(new(big.Int).Set(providerNeeded), new(big.Int).SetUint64(l.Holdings)).Cmp(max) <= 0
		amount, err := l.TopUpNeededChecked(periods, cost)
		if (err == nil) != possible {
			t.Fatalf("ledger=%+v horizon=(%d,%d) amount=%d err=%v possible=%v", l, periods, cost, amount, err, possible)
		}
		if err != nil {
			if amount != 0 || !errors.Is(err, ErrCoverageOverflow) {
				t.Fatalf("bad refusal: %d %v", amount, err)
			}
			return
		}
		funded := new(big.Int).Add(new(big.Int).SetUint64(l.ProviderBalance), new(big.Int).SetUint64(amount))
		if funded.Cmp(max) > 0 || funded.Cmp(horizon) < 0 || funded.Cmp(providerNeeded) != 0 {
			t.Fatalf("bad funded provider: %s", funded)
		}
		coverage := new(big.Int).Add(new(big.Int).Set(funded), new(big.Int).SetUint64(l.Holdings))
		if coverage.Cmp(max) > 0 || coverage.Cmp(required) < 0 {
			t.Fatalf("bad funded coverage: %s", coverage)
		}
		l.ProviderBalance = funded.Uint64()
		if err := l.Validate(); err != nil || !l.Solvent() {
			t.Fatalf("funded snapshot: %+v error=%v", l, err)
		}
	}
	edges := []uint64{0, 1, 2, math.MaxUint64 / 2, math.MaxUint64 - 1, math.MaxUint64}
	for _, h := range edges {
		for _, p := range edges {
			if p > math.MaxUint64-h {
				continue
			}
			for _, periods := range edges {
				for _, cost := range edges {
					check(Ledger{Issued: h, Holdings: h, ProviderBalance: p}, periods, cost)
				}
			}
		}
	}
	rng := rand.New(rand.NewSource(1304))
	for i := 0; i < 10000; i++ {
		issued, holdings := rng.Uint64(), rng.Uint64()
		if holdings > issued {
			issued, holdings = holdings, issued
		}
		p := rng.Uint64()
		if p > math.MaxUint64-holdings {
			p = math.MaxUint64 - holdings
		}
		buffer := rng.Uint64()
		if buffer > math.MaxUint64-(issued-holdings) {
			buffer = math.MaxUint64 - (issued - holdings)
		}
		check(Ledger{Issued: issued, Holdings: holdings, ProviderBalance: p, Policy: Policy{Buffer: buffer}}, rng.Uint64(), rng.Uint64())
		check(Ledger{Issued: issued, Holdings: holdings, ProviderBalance: p, Policy: Policy{Buffer: buffer}}, 1, rng.Uint64())
	}
}
