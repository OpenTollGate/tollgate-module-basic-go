package mintoverlap

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// tollgateGoDefaults are the seven production mints tollgate-module-basic-go
// ships, read from config_manager/config_manager_config.go defaultProductionMints().
var tollgateGoDefaults = Set{
	Implementation: "tollgate-module-basic-go",
	Mints: []string{
		"https://mint.coinos.io",
		"https://mint.minibits.cash/Bitcoin",
		"https://mint.lnserver.com",
		"https://mint.macadamia.cash",
		"https://mint.westernbtc.com",
		"https://kashu.me",
		"https://mint.cubabitcoin.org",
	},
	Rule:          "accepted as payment for access; the operator may replace the list",
	ShipsDefaults: true,
}

// fipsExitDefaults records what fr34aky/fips-exit ships. Its docs require
// MINTS to be set by the operator and give only an example, so it ships no
// defaults. Recording this as a fact is the whole point: the roadmap asks
// whether the defaults overlap, and the honest answer for this pair is that
// there is nothing to compare yet.
var fipsExitDefaults = Set{
	Implementation: "fr34aky/fips-exit",
	Mints:          nil,
	Rule:           "MINTS must be configured by the operator; the docs give mint.example.org as an example",
	ShipsDefaults:  false,
}

func TestNormalise(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://mint.coinos.io", "https://mint.coinos.io"},
		{"https://MINT.Coinos.IO", "https://mint.coinos.io"},
		{"https://mint.coinos.io/", "https://mint.coinos.io"},
		{"https://mint.coinos.io:443", "https://mint.coinos.io"},
		{"https://mint.minibits.cash/Bitcoin", "https://mint.minibits.cash/Bitcoin"},
		{"https://mint.minibits.cash/Bitcoin/", "https://mint.minibits.cash/Bitcoin"},
		{"  https://mint.coinos.io  ", "https://mint.coinos.io"},
		// Not a mint transport: must not normalise into one.
		{"ftp://mint.coinos.io", ""},
		{"mint.coinos.io", ""},
		{"", ""},
	} {
		if got := Normalise(tc.in); got != tc.want {
			t.Errorf("Normalise(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Two implementations that agree must report agreement, even when they spell
// the same mint differently.
func TestCompareFindsOverlapDespiteSpelling(t *testing.T) {
	a := Set{Implementation: "a", ShipsDefaults: true, Mints: []string{"https://mint.coinos.io", "https://a.example"}}
	b := Set{Implementation: "b", ShipsDefaults: true, Mints: []string{"https://MINT.COINOS.IO/", "https://b.example"}}
	o := Compare(a, b)
	if !o.Comparable {
		t.Fatal("two default-shipping sets reported as not comparable")
	}
	if o.Count() != 1 || o.Shared[0] != "https://mint.coinos.io" {
		t.Fatalf("overlap = %v", o.Shared)
	}
	if len(o.OnlyA) != 1 || len(o.OnlyB) != 1 {
		t.Fatalf("onlyA=%v onlyB=%v", o.OnlyA, o.OnlyB)
	}
}

// A bare zero must not be reported when one side ships nothing.
func TestCompareWithNoDefaultsIsNotARebuke(t *testing.T) {
	o := Compare(tollgateGoDefaults, fipsExitDefaults)
	if o.Comparable {
		t.Fatal("compared an implementation that ships no defaults")
	}
	if o.Note == "" {
		t.Fatal("non-comparable result gave no explanation")
	}
	// And it must name the side that ships nothing, not the other.
	if o.Note[:len("fr34aky/fips-exit")] != "fr34aky/fips-exit" {
		t.Fatalf("note blames the wrong side: %q", o.Note)
	}
	if Substantial(tollgateGoDefaults, fipsExitDefaults, 0) {
		t.Fatal("substantial overlap claimed with nothing to share")
	}
}

// The real finding, pinned so a future change to either side is visible.
func TestCurrentStakeholderStateIsRecorded(t *testing.T) {
	if len(tollgateGoDefaults.Mints) != 7 {
		t.Fatalf("tollgate-module-basic-go default count changed: %d", len(tollgateGoDefaults.Mints))
	}
	if fipsExitDefaults.ShipsDefaults {
		t.Fatal("fips-exit now ships defaults; update this fixture and the overlap finding")
	}
}

func TestSubstantialThreshold(t *testing.T) {
	a := Set{Implementation: "a", ShipsDefaults: true, Mints: []string{"https://x.example", "https://y.example"}}
	b := Set{Implementation: "b", ShipsDefaults: true, Mints: []string{"https://x.example", "https://z.example"}}
	if !Substantial(a, b, 0) {
		t.Fatal("any overlap rejected at zero fraction")
	}
	if !Substantial(a, b, 0.5) {
		t.Fatal("half overlap rejected at 0.5")
	}
	if Substantial(a, b, 0.75) {
		t.Fatal("half overlap accepted at 0.75")
	}
	// Disjoint sets are never substantial.
	c := Set{Implementation: "c", ShipsDefaults: true, Mints: []string{"https://q.example"}}
	if Substantial(a, c, 0) {
		t.Fatal("disjoint sets called substantial")
	}
}

// The inventory round-trips, so an operator or a CI job can read the same
// facts without this package.
func TestInventoryRoundTrips(t *testing.T) {
	type doc struct {
		Sets []Set `json:"sets"`
	}
	d := doc{Sets: []Set{tollgateGoDefaults, fipsExitDefaults}}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mints.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	var back doc
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Sets) != 2 || back.Sets[0].Implementation != tollgateGoDefaults.Implementation {
		t.Fatalf("round trip lost data: %+v", back)
	}
}
