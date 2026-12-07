package mintoverlap

import "testing"

// The shared default list exists so that "agree substantial overlap" stops being
// an aspiration. It is a proposal both sides can adopt: a short, deliberately
// small set that an operator of either implementation can be pointed at without
// picking every mint in either project's history.
//
// These tests pin the properties the list has to have to be worth adopting, not
// the exact membership. Membership may change; the properties may not.

func TestSharedDefaultsAreWellFormed(t *testing.T) {
	list := SharedDefaults()
	if len(list) == 0 {
		t.Fatal("the shared default list is empty; there is nothing to agree on")
	}
	for _, m := range list {
		if got := Normalise(m); got == "" {
			t.Errorf("%q does not normalise to a usable mint URL", m)
		} else if got != m {
			t.Errorf("%q is not in normal form; it should be written as %q so two "+
				"implementations comparing it by string agree", m, got)
		}
	}
}

func TestSharedDefaultsHaveNoDuplicates(t *testing.T) {
	seen := map[string]bool{}
	for _, m := range SharedDefaults() {
		n := Normalise(m)
		if seen[n] {
			t.Errorf("%q appears more than once after normalisation", m)
		}
		seen[n] = true
	}
}

// A shared list that does not intersect the implementations it is meant to unite
// is decoration. This is the test that keeps the proposal honest.
func TestSharedDefaultsIntersectTollGate(t *testing.T) {
	shared := Set{
		Implementation: "shared-default-list",
		Mints:          SharedDefaults(),
		Rule:           "proposed common defaults",
		ShipsDefaults:  true,
	}
	o := Compare(shared, tollgateGoDefaults)
	if !o.Comparable {
		t.Fatalf("comparison not comparable: %s", o.Note)
	}
	if o.Count() == 0 {
		t.Fatalf("the shared list shares no mint with TollGate's shipped defaults; "+
			"it cannot be adopted by both sides. shared=%v tollgate=%v",
			shared.Mints, tollgateGoDefaults.Mints)
	}
}

// The point of a *shared* list is that an operator on either side can reach the
// same mint. Substantial() judged against the smaller side must therefore hold
// with a real fraction, not merely a non-zero count.
func TestSharedDefaultsAreSubstantialForTollGate(t *testing.T) {
	shared := Set{
		Implementation: "shared-default-list",
		Mints:          SharedDefaults(),
		ShipsDefaults:  true,
	}
	if !Substantial(shared, tollgateGoDefaults, 0.5) {
		o := Compare(shared, tollgateGoDefaults)
		t.Fatalf("at least half the smaller list should be shared, got %d of %d "+
			"(shared=%v)", o.Count(), len(shared.normalised()), o.Shared)
	}
}

// fips-exit ships nothing, so the shared list is what it would adopt wholesale.
// Adopting it must produce a comparable, non-trivial overlap rather than the
// undefined result that Compare correctly reports today.
func TestSharedDefaultsMakeFipsExitComparableWhenAdopted(t *testing.T) {
	adopted := Set{
		Implementation: "fr34aky/fips-exit (adopting the shared list)",
		Mints:          SharedDefaults(),
		Rule:           "MINTS defaults to the shared list; operator may replace it",
		ShipsDefaults:  true,
	}
	shared := Set{
		Implementation: "shared-default-list",
		Mints:          SharedDefaults(),
		ShipsDefaults:  true,
	}
	o := Compare(adopted, shared)
	if !o.Comparable {
		t.Fatalf("adopting the shared list should be comparable, got: %s", o.Note)
	}
	if o.Count() != len(shared.normalised()) {
		t.Fatalf("adopting the shared list should be a complete match, got %d of %d",
			o.Count(), len(shared.normalised()))
	}
}

// The list is deliberately short. A long list is not a compromise, it is both
// projects' defaults concatenated, and it would make every operator trust mints
// they never chose. This is a policy assertion, so it is generous but bounded.
func TestSharedDefaultsStaySmall(t *testing.T) {
	const limit = 4
	if n := len(SharedDefaults()); n > limit {
		t.Fatalf("the shared list has %d entries; keeping it at or below %d is what "+
			"makes it a proposal rather than a concatenation", n, limit)
	}
}
