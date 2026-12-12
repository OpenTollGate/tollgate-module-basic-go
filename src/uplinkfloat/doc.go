// Package uplinkfloat models the provider-funded float an uplink reseller
// runs, as arithmetic over a point-in-time snapshot: no network calls, no
// persistence, no clock. It answers three questions and refuses a fourth.
//
// The books it models
//
//	I  ecash issued to customers (gross, denomination sum, in Unit)
//	R  operator wallet holdings, counted from the proofs on this host
//	P  provider balance the operator can spend on top-ups (prepaid data)
//	O  outstanding: ecash in customers' hands, O = I - R
//	C  coverage: the resources that can still serve O, C = P + R
//
// A customer holds ecash until they spend it here. R is the part of I that
// has come back to us and has not yet been converted into provider balance:
// it is ours to spend, and it is simultaneously no longer outstanding. That
// is why R appears on both sides of the solvency test and is not a
// double-count: O measures what customers can still redeem, C measures what
// we can pay out or serve from.
//
// The operator is solvent when C covers O plus a reserve (Policy.Buffer):
//
//	C >= O + Buffer        equivalently      P + 2R >= I + Buffer
//
// TopUpNeeded answers the provisioning question rather than the solvency one:
// how much provider balance must be added so that both the solvency test and
// a forward-horizon commitment (targetPeriods * perPeriodCost of provider
// service) hold at once.
//
// # R is a lower bound, and the report says so
//
// R is not observable. What this host can count is the set of proofs in the
// wallet database; what the mint records for the operator's derivation ranges
// is a different set, held by a different party, and the two disagree after
// crashes, lost writes, or a proof spent from elsewhere. There is no local
// input that proves a proof is still live — liveness is a mint claim, and
// checking it requires the network, which this package deliberately does not
// do.
//
// Consequently Coverage is not a balance and must never be reported as one:
// it is a lower bound on what the operator could cover, because the counted
// holdings can miss live proofs (a row not yet flushed, a proof in a
// derivation range the wallet never recorded). Report carries that fact in
// LowerBound rather than as prose in a caller, and carries the size and sign
// of the disagreement in Drift when an external observation (the mint's
// record) is supplied.
//
// Drift is counted minus observed, so a positive Drift is the case where the
// lower-bound claim does not hold: the counted holdings include proofs an
// external record does not recognise, the figure may be an overcount, and the
// report sets LowerBound to false. A caller must not treat Solvent() == true as
// a green light in that state — the obligations may be real while the cover is
// not. A negative Drift (the count is short) leaves the lower-bound claim
// intact. This package reports the condition; it does not hide it by
// re-counting.
//
// # What this package cannot tell you
//
// It cannot tell you the mint is honest, that a provider balance is real, or
// that a customer will ever redeem. It is a statement about arithmetic on a
// snapshot, and every figure it produces is only as good as the snapshot.
package uplinkfloat
