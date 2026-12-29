// Package uplinkfloat evaluates a provider-funded float as a numerical snapshot:
// no network calls, persistence, clock, transfers or redemption operations.
//
// # Accounting contract
//
//	L  Liabilities: outstanding obligations supplied explicitly by the caller
//	H  Holdings: current independently redeemable assets, excluding own claims
//	P  ProviderBalance: separate current provider assets, with no overlap with H
//	O  Outstanding() = L
//	C  Coverage() = P + H
//	Required() = L + Policy.Buffer
//
// All amounts must be valued in the same unit on an economically valid basis.
// A matching Unit string does not establish valuation. Completeness of L,
// ownership, freshness, availability and independent backing of assets are
// caller assumptions, not facts this package can validate.
//
// Moving assets from H to P must not change L: (40,60,0) -> (40,0,60)
// preserves Outstanding=40 and Coverage=60. Service redemption can reduce L
// without increasing H: one's own returned claims are not independent assets.
// For example, serving 10 units at a provider cost of 8 can change
// (40,0,60) -> (30,0,52), assuming those obligations are actually discharged.
// These are supplied snapshots, not implemented transaction operations.
//
// Migration: the unreleased Issued field is removed from Ledger and Report.
// Supply actual outstanding Liabilities; do not rename a gross issuance total
// or derive it from current Holdings. There is no general automatic conversion
// from the old fields: discharged liabilities and current assets differ.
// Holdings may exceed Liabilities; that is not an arithmetic error.
//
// # Arithmetic and provisioning
//
// Solvent is a numerical comparison C >= Required only. Validate rejects
// coverage overflow and liabilities plus buffer overflow using typed errors;
// it does not verify financial backing. Solvent fails closed on invalid input.
// Coverage and Required saturate at math.MaxUint64 when inspected unchecked.
//
// TopUpNeededChecked validates both the input and the funded snapshot. A nil
// error guarantees representable provider addition, numerical solvency and
// provider balance at least the saturated targetPeriods * perPeriodCost.
// This is a pre-spend horizon, NOT solvency after spending that horizon.
// An unrepresentable funded snapshot returns a typed overflow error and an
// unusable zero amount. Deprecated TopUpNeeded does not validate its inputs.
//
// # Backing is unverified
//
// Local asset counts may undercount or overcount (including stale spent proofs).
// Report never establishes a lower bound or a reconciled live balance.
// Deprecated LowerBound is always false, meaning unknown/not established,
// not proven overcount. ReportAgainst supplies only a numeric comparison:
// Observed says a number was supplied; Drift is Holdings minus that number,
// saturated at the int64 ends. Positive, negative and zero drift all leave
// live backing unknown. Neither method verifies providers, mints or liabilities.
package uplinkfloat
