package mintoverlap

// SharedDefaults is a short, proposed common default mint list, meant to be
// adopted by both TollGate and fips-exit so that automatic overlap stops being
// zero.
//
// This list is a proposal, not an agreement. Nothing here asserts that any
// operator accepts these mints: a mint URL is a string, and two sides shipping
// the same string does not by itself settle terms, fees, unit, or whether an
// operator trusts the issuer. What a shared default buys is the absence of an
// avoidable mismatch — a router and an exit that would otherwise never settle a
// first token because nobody named a common issuer.
//
// The choice is deliberately narrow:
//
//   - mint.coinos.io is first in tollgate-module-basic-go's shipped defaults
//     (config_manager/config_manager_config.go defaultProductionMints()), so
//     adopting it here guarantees a non-empty intersection with that project
//     without asking it to change anything.
//   - fips-exit ships no defaults at all (its docs require the operator to set
//     MINTS), so it can adopt this list wholesale with no conflict.
//
// Keeping it to one entry is the point. A longer list would be the union of two
// projects' preferences and would ask every operator to trust issuers they never
// chose; one common mint is enough for a payment to be possible, which is the
// whole objective.
//
// Entries must be in Normalise form so that string comparison between two
// implementations agrees with semantic comparison.
func SharedDefaults() []string {
	return []string{
		"https://mint.coinos.io",
	}
}

// SharedRule states, in one sentence, what adopting the shared list means, so
// that neither side has to infer it from the other.
//
// It is phrased as an operator-visible default rather than a policy the
// software enforces: the shipped value, replaceable by the operator. That
// matches how both projects already treat mint configuration, and it avoids
// claiming an acceptance rule either side has not agreed to.
func SharedRule() string {
	return "accepted as payment for access by default; the operator may replace the list"
}
