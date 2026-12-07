package tollwallet

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mintDefaultsPath is the shared default list both TollGate and fips-exit
// consume (docs/architecture/shared-mint-defaults-decision.md). Read from the
// repo root so the artifact cannot drift from the canonicaliser that judges it.
const mintDefaultsPath = "../../config/mint-defaults.json"

type mintDefaultsFile struct {
	Revision int      `json:"revision"`
	Mints    []string `json:"mints"`
}

func loadSharedMintDefaults(t *testing.T) mintDefaultsFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(mintDefaultsPath))
	if err != nil {
		t.Fatalf("read %s: %v", mintDefaultsPath, err)
	}
	var doc mintDefaultsFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", mintDefaultsPath, err)
	}
	if doc.Revision < 1 {
		t.Fatalf("%s has revision %d, want >= 1", mintDefaultsPath, doc.Revision)
	}
	if len(doc.Mints) == 0 {
		t.Fatalf("%s carries no mints; a shared default list must not be empty", mintDefaultsPath)
	}
	return doc
}

// TestSharedMintDefaultsAreAlreadyCanonical keeps the shared artifact free of
// the spelling differences that cost real money in #375/#480, where
// https://mint.example:443 and https://mint.example became two wallets with two
// keyset counters. Every entry must already be in the form normalizeMintURL
// produces, so a consumer never has to normalise before comparing — and so the
// two projects can compare strings and get the same answer.
func TestSharedMintDefaultsAreAlreadyCanonical(t *testing.T) {
	doc := loadSharedMintDefaults(t)
	seen := make(map[string]int, len(doc.Mints))

	for i, m := range doc.Mints {
		if got := normalizeMintURL(m); got != m {
			t.Errorf("shared mints[%d] = %q is not canonical; normalizeMintURL gives %q — store the canonical form", i, m, got)
		}
		if !strings.HasPrefix(m, "https://") {
			t.Errorf("shared mints[%d] = %q, want https:// (a default list ships https only)", i, m)
		}
		if !strings.Contains(strings.TrimPrefix(m, "https://"), "/") {
			t.Errorf("shared mints[%d] = %q has no path; normalizeMintURL stores a pathless mint as '/'", i, m)
		}
		if strings.Contains(m, ":443") || strings.Contains(m, ":80") {
			t.Errorf("shared mints[%d] = %q carries a scheme default port", i, m)
		}
		if strings.Contains(strings.ToLower(m), "testnut") {
			t.Errorf("shared mints[%d] = %q is a test mint; those never appear in the production artifact", i, m)
		}
		if prev, dup := seen[normalizeMintURL(m)]; dup {
			t.Errorf("shared mints[%d] duplicates mints[%d] after normalization", i, prev)
		}
		seen[normalizeMintURL(m)] = i
	}
}

// TestNormalizeMintFoldsAdversarialSpellings is the cross-project contract: for
// each pair, the two spellings are ONE mint. fips-exit's mint::name must agree
// on these or the router and the exit hold different identities for the same
// custodian, which is exactly the defect the shared list exists to prevent.
func TestNormalizeMintFoldsAdversarialSpellings(t *testing.T) {
	cases := []struct{ a, b string }{
		{"https://mint.example", "https://mint.example:443"},
		{"https://mint.example", "https://MINT.EXAMPLE"},
		{"https://mint.example", "https://mint.example/"},
		{"https://mint.example", "HTTPS://mint.example"},
		{"https://mint.example/Bitcoin", "https://mint.example/Bitcoin/"},
		{"https://mint.example/Bitcoin", "https://mint.example:443/Bitcoin"},
		{"https://mint.example/Bitcoin", "https://user:pw@mint.example/Bitcoin"},
		{"https://mint.example/Bitcoin", "https://mint.example/Bitcoin?x=1#f"},
	}
	for _, c := range cases {
		if got, want := normalizeMintURL(c.b), normalizeMintURL(c.a); got != want {
			t.Errorf("normalizeMintURL(%q) = %q, want %q (same mint as %q)", c.b, got, want, c.a)
		}
	}
}

// TestNormalizeMintKeepsDistinctMintsApart is the other half: a normaliser that
// folds too much is worse than one that folds too little, because two genuinely
// different mints would share one wallet's counters.
func TestNormalizeMintKeepsDistinctMintsApart(t *testing.T) {
	cases := []struct{ a, b string }{
		{"https://mint.example", "https://mint.example/Bitcoin"},
		{"https://mint.example/a", "https://mint.example/b"},
		{"https://mint.example", "https://other.example"},
		{"https://mint.example", "https://mint.example:8443"},
		{"https://mint.example/Bitcoin", "https://mint.example/Liquid"},
	}
	for _, c := range cases {
		if normalizeMintURL(c.a) == normalizeMintURL(c.b) {
			t.Errorf("normalizeMintURL folded two distinct mints together: %q and %q both gave %q",
				c.a, c.b, normalizeMintURL(c.a))
		}
	}
}

// TestSharedMintDefaultsGuardCanFail proves the canonical-form checks above are
// live: each value here must be REJECTED by them. A guard nobody has seen fail
// is decoration, and the #375/#480 class is exactly what it defends against.
func TestSharedMintDefaultsGuardCanFail(t *testing.T) {
	for _, bad := range []string{
		"https://mint.example:443",
		"https://mint.example:80",
		"http://MINT.example",
		"https://mint.example//",
		"https://user:pw@mint.example",
	} {
		if normalizeMintURL(bad) == bad {
			t.Errorf("%q passed the canonical-form check; the guard would not fire on it", bad)
		}
	}
}
