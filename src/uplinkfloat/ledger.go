package uplinkfloat

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
)

// Sentinel errors for snapshots and funded states the checked APIs reject. Wrapped by
// *IllegalStateError, so both errors.Is against these and errors.As to the
// typed error work.
var (
	// ErrCoverageOverflow: provider balance plus holdings does not fit in a
	// uint64. Saturating here would report a coverage the ledger never had, so
	// the state is rejected instead.
	ErrCoverageOverflow = errors.New("uplinkfloat: coverage overflows uint64")
	// ErrRequiredOverflow: outstanding plus buffer cannot be represented.
	// Saturation would hide a deficit even at maximum coverage.
	ErrRequiredOverflow = errors.New("uplinkfloat: required coverage overflows uint64")
	// ErrProviderBalanceOverflow: adding a top-up cannot be represented.
	ErrProviderBalanceOverflow = errors.New("uplinkfloat: funded provider balance overflows uint64")
)

// IllegalStateError reports unrepresentable snapshot arithmetic, without clamping.
type IllegalStateError struct {
	// Field names the offending value ("provider_balance" or "outstanding").
	Field string
	// Operand names the second addition operand; top_up is a proposed addition.
	Operand string
	// Value and Bound are the operands (including supplied outstanding), so an
	// operator can see which two numbers disagreed. They are exact, never
	// saturated: a saturated placeholder would hide the violated relation.
	Value uint64
	Bound uint64
	// Err is the sentinel this error wraps.
	Err error
}

func (e *IllegalStateError) Error() string {
	return fmt.Sprintf("%v (%s = %d, %s = %d)",
		e.Err, e.Field, e.Value, e.Operand, e.Bound)
}

// Unwrap exposes the sentinel to errors.Is.
func (e *IllegalStateError) Unwrap() error { return e.Err }

// Policy is the reserve an operator chooses to keep on top of outstanding
// ecash, and therefore part of every solvency answer. Its zero value is a zero
// buffer — "cover exactly what customers can redeem and not one unit more" —
// which is a legitimate but aggressive setting; an operator normally sets
// Buffer to a period or two of provider cost.
//
// Policy is a field of Ledger so that Solvent and TopUpNeeded need no extra
// argument, and so a snapshot cannot be evaluated twice against different
// reserves without it being visible in the code. Set it deliberately: a
// forgotten Buffer reads as zero.
type Policy struct {
	// Buffer is the reserve held in the same Unit as the ledger figures.
	Buffer uint64
}

// Ledger is a point-in-time numerical snapshot. All amounts must be valued
// in the same Unit on an economically valid basis supplied by the caller.
// Matching unit labels alone does not establish valuation or backing.
// It is a value type with no external handles; copies are independent.
type Ledger struct {
	// Liabilities is the outstanding obligation supplied by the caller, not gross
	// issuance minus current assets. Completeness is not verified here.
	Liabilities uint64
	// Holdings is current independently redeemable asset value, excluding both
	// ProviderBalance and the operator's own returned claims. Backing is unverified.
	Holdings uint64
	// ProviderBalance is current provider asset value, excluding Holdings.
	// Availability, valuation and ownership are caller assumptions, not verified.
	ProviderBalance uint64
	// Unit names the denomination of every figure above ("sat", "MiB", …).
	Unit string
	// Policy carries the reserve used by Solvent and TopUpNeeded.
	Policy Policy
}

// Outstanding returns the supplied liabilities, independently of asset location.
func (l Ledger) Outstanding() uint64 { return l.Liabilities }

// Coverage adds the two distinct current assets, saturating at math.MaxUint64.
// Validate rejects overflow; the total does not verify live backing.
func (l Ledger) Coverage() uint64 {
	sum, carry := bits.Add64(l.ProviderBalance, l.Holdings, 0)
	if carry != 0 {
		return math.MaxUint64
	}
	return sum
}

// Required is the coverage the ledger must reach to be solvent: outstanding
// ecash plus the policy buffer, saturating at math.MaxUint64. Validate rejects
// overflow; this saturated accessor alone is not a solvency verdict.
func (l Ledger) Required() uint64 {
	sum, carry := bits.Add64(l.Outstanding(), l.Policy.Buffer, 0)
	if carry != 0 {
		return math.MaxUint64
	}
	return sum
}

// Solvent reports whether Coverage covers Required. Equality is solvent: a
// position with exactly Buffer of headroom over outstanding ecash passes.
// Invalid snapshots always return false; use Validate for the reason.
//
// Solvent tests the supplied numerical snapshot only. It does not verify live
// assets, liability completeness, valuation, or backing.
func (l Ledger) Solvent() bool {
	return l.Validate() == nil && l.Coverage() >= l.Required()
}

// TopUpNeeded is the provider balance that must be added so that both of these
// hold at the same time:
//
//	Coverage() >= Outstanding() + Policy.Buffer   (solvency)
//	ProviderBalance >= targetPeriods * perPeriodCost   (forward commitment)
//
// A top-up raises Coverage by exactly its own size, so the two requirements
// translate into two lower bounds on the top-up and the answer is the larger of
// them. It saturates: an already-covered position returns 0, never a negative
// number, and targetPeriods * perPeriodCost saturates at math.MaxUint64 rather
// than wrapping to a small product.
//
// The forward-commitment term is provider spend, not customer redemption: it
// reserves the service the operator has promised to buy over the horizon even
// when no customer has redeemed yet.
//
// Deprecated: use TopUpNeededChecked to reject invalid snapshots. This legacy
// method does not validate; its result (including zero) is meaningless on an
// invalid ledger and must not be interpreted as sufficient funding.
func (l Ledger) TopUpNeeded(targetPeriods, perPeriodCost uint64) uint64 {
	return max64(
		subSat(l.Required(), l.Coverage()),
		subSat(mulSat(targetPeriods, perPeriodCost), l.ProviderBalance),
	)
}

// TopUpNeededChecked validates both the input and the funded snapshot. A nil
// error guarantees that adding the amount to ProviderBalance is representable,
// yields a valid, solvent snapshot, and meets the saturated provider horizon.
// An unrepresentable funded snapshot returns *IllegalStateError wrapping
// ErrProviderBalanceOverflow or ErrCoverageOverflow with the offending operands.
// On error the returned amount is zero and unusable, not a funding recommendation.
// Like TopUpNeeded, the horizon product saturates at math.MaxUint64; it is
// snapshot coverage AND provider horizon availability, not post-spend solvency.
func (l Ledger) TopUpNeededChecked(targetPeriods, perPeriodCost uint64) (uint64, error) {
	if err := l.Validate(); err != nil {
		return 0, err
	}
	amount := l.TopUpNeeded(targetPeriods, perPeriodCost)
	// Both deficit terms currently bound amount by MaxUint64-ProviderBalance
	// on valid inputs. Check the addition explicitly before validating coverage
	// so a future recommendation change cannot wrap the funded provider field.
	funded, carry := bits.Add64(l.ProviderBalance, amount, 0)
	if carry != 0 {
		return 0, &IllegalStateError{
			Field: "provider_balance", Operand: "top_up",
			Value: l.ProviderBalance, Bound: amount, Err: ErrProviderBalanceOverflow,
		}
	}
	l.ProviderBalance = funded
	if err := l.Validate(); err != nil {
		return 0, err
	}
	return amount, nil
}

// Validate rejects arithmetic overflow with an *IllegalStateError wrapping
// ErrCoverageOverflow or ErrRequiredOverflow. It never clamps or repairs.
// A nil error establishes representable arithmetic only, not backing.
func (l Ledger) Validate() error {
	if _, carry := bits.Add64(l.ProviderBalance, l.Holdings, 0); carry != 0 {
		// Report the operands, not their saturated sum: the sum is always
		// MaxUint64 here and names no input an operator could go and check.
		return &IllegalStateError{
			Field:   "provider_balance",
			Operand: "holdings",
			Value:   l.ProviderBalance,
			Bound:   l.Holdings,
			Err:     ErrCoverageOverflow,
		}
	}
	if outstanding := l.Outstanding(); outstanding > math.MaxUint64-l.Policy.Buffer {
		return &IllegalStateError{
			Field: "outstanding", Operand: "buffer",
			Value: outstanding, Bound: l.Policy.Buffer, Err: ErrRequiredOverflow,
		}
	}
	return nil
}

// Report is a numerical evaluation of a supplied snapshot, not proof of backing.
// It is safe to copy and serialize; observations are numeric comparisons only.
type Report struct {
	Unit string

	Liabilities     uint64
	Holdings        uint64
	ProviderBalance uint64

	Outstanding uint64
	Coverage    uint64
	// Required is the bar Coverage is measured against, Outstanding plus
	// Buffer. It is carried so an operator can read the verdict and its margin
	// from one struct instead of recomputing the comparison.
	Required uint64
	Buffer   uint64
	// Solvent is a numerical verdict only, not a live-backing guarantee.
	Solvent bool

	// LowerBound is always false: a lower bound is not established by these APIs.
	// False means unknown, not proven overcount.
	// Deprecated: these snapshot APIs cannot establish live backing.
	LowerBound bool

	// Drift is counted holdings minus an externally observed holdings figure,
	// negative when the local count is short and positive when it is long. It
	// is set only when the report was built against an observation
	// (ReportAgainst); a plain Report leaves it 0 with Observed false. The
	// difference is saturated at the int64 ends — see driftOf.
	Drift int64

	// Observed states only that a comparison figure was supplied, not verified.
	Observed bool
}

// Report evaluates the snapshot with unknown backing and no comparison figure.
// It returns an *IllegalStateError for arithmetic Validate rejects.
func (l Ledger) Report() (Report, error) {
	return l.buildReport(0, false)
}

// ReportAgainst compares Holdings with a supplied number without rewriting the
// ledger. Drift is counted minus supplied, saturated at the int64 ends.
// Positive, negative and zero drift all leave backing unverified: the number
// supplies no evidence of freshness, ownership, liveness or provider assets.
func (l Ledger) ReportAgainst(observed uint64) (Report, error) {
	return l.buildReport(observed, true)
}

func (l Ledger) buildReport(observed uint64, hasObserved bool) (Report, error) {
	if err := l.Validate(); err != nil {
		return Report{}, err
	}
	r := Report{
		Unit:            l.Unit,
		Liabilities:     l.Liabilities,
		Holdings:        l.Holdings,
		ProviderBalance: l.ProviderBalance,
		Outstanding:     l.Outstanding(),
		Coverage:        l.Coverage(),
		Required:        l.Required(),
		Buffer:          l.Policy.Buffer,
		Solvent:         l.Solvent(),
		LowerBound:      false,
	}
	if hasObserved {
		r.Observed = true
		r.Drift = driftOf(l.Holdings, observed)
	}
	return r, nil
}

// driftOf is counted minus observed, returned as a saturating int64 difference.
// The saturation bounds are the representable int64 ends, not
// math.MaxUint64/2: a difference larger than MaxInt64 is still unambiguous in
// sign, and the sign is what the report uses.
func driftOf(counted, observed uint64) int64 {
	switch {
	case counted >= observed:
		d := counted - observed
		if d > math.MaxInt64 {
			return math.MaxInt64
		}
		return int64(d)
	default:
		d := observed - counted
		if d > uint64(math.MaxInt64)+1 {
			return math.MinInt64
		}
		return -int64(d)
	}
}

func subSat(a, b uint64) uint64 {
	if b >= a {
		return 0
	}
	return a - b
}

func mulSat(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	if hi != 0 {
		return math.MaxUint64
	}
	return lo
}

func max64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}
