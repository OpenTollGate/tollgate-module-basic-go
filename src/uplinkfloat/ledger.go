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
	// ErrHoldingsExceedIssued: the operator counts more ecash than it ever
	// issued. Outstanding would be a nonsense (negative) quantity; a caller
	// that sees this has a bookkeeping bug, not a float problem.
	ErrHoldingsExceedIssued = errors.New("uplinkfloat: operator holdings exceed issued ecash")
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

// IllegalStateError reports a ledger snapshot that cannot be interpreted at
// all. It is returned rather than clamped: a snapshot with holdings above
// issuance is not a low balance, it is a disagreement between the operator's
// records, and silently folding it to zero would hide the exact condition an
// operator needs to see.
type IllegalStateError struct {
	// Field names the offending snapshot field ("holdings", "provider_balance", "outstanding").
	Field string
	// Operand names the second half of the violated relation: "holdings >
	// issued" carries Field "holdings", Operand "issued". Every illegal state
	// this package rejects carries both operands; outstanding is derived as
	// issued minus holdings, and "top_up" is the proposed addition.
	Operand string
	// Value and Bound are the operands (including derived outstanding), so an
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

// Ledger is a point-in-time snapshot of a provider-funded float position. All
// monetary fields are non-negative integers in Unit; the package performs no
// rounding, so Unit should name the smallest indivisible denomination the
// provider speaks (for a data balance, typically the unit the top-up is priced
// in, not sats).
//
// Ledger is a value type with exported fields: build one, Validate it, then
// ask it questions. It holds no locks, no state and no external handle, so
// copies are independent and every method is safe for concurrent use.
type Ledger struct {
	// Issued is the total ecash issued to customers, gross, never net of
	// redemption.
	Issued uint64
	// Holdings is the operator's own wallet holdings counted from local
	// proofs. It is a LOWER BOUND on the truth, not a balance: see the
	// package comment.
	Holdings uint64
	// ProviderBalance is what the operator can still spend at the uplink
	// provider on top-ups, as last observed from the provider.
	ProviderBalance uint64
	// Unit names the denomination of every figure above ("sat", "MiB", …).
	Unit string
	// Policy carries the reserve used by Solvent and TopUpNeeded.
	Policy Policy
}

// Outstanding is ecash customers still hold and can still redeem: issued minus
// what has come back to the operator. It saturates at zero, but a snapshot that
// would need the saturation is rejected by Validate rather than reported, so
// the saturation only matters for callers who inspect an unvalidated Ledger.
func (l Ledger) Outstanding() uint64 {
	if l.Holdings >= l.Issued {
		return 0
	}
	return l.Issued - l.Holdings
}

// Coverage is what can still serve outstanding ecash: the provider balance plus
// the operator holdings. It saturates at math.MaxUint64; Validate rejects an
// overflowing snapshot.
//
// Coverage is not a balance and is not "money we have": the holdings are
// ecash, the provider balance is prepaid service, and the two are not
// interchangeable at par. Coverage answers "can this position serve its
// outstanding obligations and its forward commitment", nothing more.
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
// Solvent == true is not a statement that the money is there. Coverage rests on
// Holdings, which is a lower bound on what the operator actually holds, so a
// solvent verdict is trustworthy; coverage that is an overcount (see
// Report.Drift) makes the verdict optimistic and the Report says so via
// LowerBound.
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

// Validate rejects snapshots that cannot be interpreted, returning an
// *IllegalStateError wrapping ErrHoldingsExceedIssued, ErrCoverageOverflow,
// or ErrRequiredOverflow.
// It never clamps and never repairs. A nil return means every other method's
// answer is meaningful for this snapshot.
func (l Ledger) Validate() error {
	if l.Holdings > l.Issued {
		return &IllegalStateError{
			Field:   "holdings",
			Operand: "issued",
			Value:   l.Holdings,
			Bound:   l.Issued,
			Err:     ErrHoldingsExceedIssued,
		}
	}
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

// Report is a rendered evaluation of a Ledger: every figure the operator needs
// to act on, plus the two statements the numbers themselves cannot make — how
// much of the position is unobservable (LowerBound) and in which direction the
// count is wrong (Drift).
//
// Report is a snapshot like Ledger, safe to copy and to serialise. Callers must
// read the caveat fields before acting: Coverage is a lower bound unless
// LowerBound is false, in which case it is an overcount and Solvent is
// optimistic.
type Report struct {
	Unit string

	Issued          uint64
	Holdings        uint64
	ProviderBalance uint64

	Outstanding uint64
	Coverage    uint64
	// Required is the bar Coverage is measured against, Outstanding plus
	// Buffer. It is carried so an operator can read the verdict and its margin
	// from one struct instead of recomputing the comparison.
	Required uint64
	Buffer   uint64
	Solvent  bool

	// LowerBound states whether Coverage is a lower bound on what the
	// operator could actually cover. True means the counted holdings can only
	// miss holdings, so the true coverage is at least Coverage. False means the
	// count includes proofs an external record does not recognise, so Coverage
	// may exceed the truth.
	LowerBound bool

	// Drift is counted holdings minus an externally observed holdings figure,
	// negative when the local count is short and positive when it is long. It
	// is set only when the report was built against an observation
	// (ReportAgainst); a plain Report leaves it 0 with Observed false. The
	// difference is saturated at the int64 ends — see driftOf.
	Drift int64

	// Observed states whether an external holdings figure was supplied.
	Observed bool
}

// Report renders the snapshot without an external observation: the figures are
// reported with LowerBound true and Drift unknown. It returns an
// *IllegalStateError for a snapshot Validate rejects, so a caller cannot print
// a report for books that do not add up.
func (l Ledger) Report() (Report, error) {
	return l.buildReport(0, false)
}

// ReportAgainst renders the snapshot against an externally observed holdings
// figure — typically the count the mint's records imply for the operator's
// derivation ranges — and reports the drift between it and the local count.
//
// The direction matters and is not symmetric:
//
//   - observed > Holdings (negative Drift): the local count is short, so
//     Coverage understates what the operator holds. LowerBound stays true.
//   - observed < Holdings (positive Drift): the local count includes proofs the
//     external record does not recognise — spent, or never ours. Coverage
//     may overstate, so LowerBound is false and Solvent must be read as
//     optimistic until the count is reconciled.
//   - observed == Holdings: the two agree at this instant. LowerBound remains
//     true, because agreement now says nothing about liveness later.
//
// ReportAgainst never rewrites the ledger to the observed figure: adopting an
// external count silently is how a local bookkeeping bug becomes permanent.
func (l Ledger) ReportAgainst(observed uint64) (Report, error) {
	return l.buildReport(observed, true)
}

func (l Ledger) buildReport(observed uint64, hasObserved bool) (Report, error) {
	if err := l.Validate(); err != nil {
		return Report{}, err
	}
	r := Report{
		Unit:            l.Unit,
		Issued:          l.Issued,
		Holdings:        l.Holdings,
		ProviderBalance: l.ProviderBalance,
		Outstanding:     l.Outstanding(),
		Coverage:        l.Coverage(),
		Required:        l.Required(),
		Buffer:          l.Policy.Buffer,
		Solvent:         l.Solvent(),
		LowerBound:      true,
	}
	if hasObserved {
		r.Observed = true
		r.Drift = driftOf(l.Holdings, observed)
		if r.Drift > 0 {
			r.LowerBound = false
		}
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
