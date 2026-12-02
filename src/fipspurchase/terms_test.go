package fipspurchase

import "testing"

func TestTermsPreflightRejectsIncompatibleOffers(t *testing.T) {
	terms := `{"version":1,"exit":{"npub":"npub1exit"},"mints":["https://mint.a"],` +
		`"methods":["cashu"],"packages":[{"id":"1gb","bytes":1000000000,"sat":500,"days":30}]}`
	if err := Preflight(terms, "npub1exit", "1gb", []string{"https://mint.a"}); err != nil {
		t.Fatalf("compatible offer refused: %v", err)
	}
	cases := map[string]struct {
		terms, npub, pkg string
		mints            []string
	}{
		"unknown version":      {`{"version":2,"exit":{"npub":"npub1exit"},"mints":["https://mint.a"],"methods":["cashu"],"packages":[]}`, "npub1exit", "1gb", []string{"https://mint.a"}},
		"wrong exit npub":      {terms, "npub1other", "1gb", []string{"https://mint.a"}},
		"package not sold":     {terms, "npub1exit", "9gb", []string{"https://mint.a"}},
		"no overlapping mint":  {terms, "npub1exit", "1gb", []string{"https://mint.b"}},
		"empty accepted mints": {terms, "npub1exit", "1gb", nil},
		"unreadable terms":     {`not json`, "npub1exit", "1gb", []string{"https://mint.a"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if err := Preflight(c.terms, c.npub, c.pkg, c.mints); err == nil {
				t.Fatal("incompatible offer passed preflight")
			}
		})
	}
}

// Two spellings of one mint are one mint. A mismatch here would refuse a purchase
// that can settle, or accept one that cannot.
func TestMintOverlapIgnoresSpelling(t *testing.T) {
	exitMints := []string{"HTTPS://Mint.Example:443/"}
	for _, held := range []string{"https://mint.example", "http://mint.example", "https://mint.example/other"} {
		got := mintsOverlap(exitMints, []string{held})
		want := held == "https://mint.example"
		if got != want {
			t.Fatalf("%q overlap = %v want %v", held, got, want)
		}
	}
	// No scheme is unusable, not guessed into one.
	if mintsOverlap([]string{"mint.example"}, []string{"https://mint.example"}) {
		t.Fatal("a scheme-less mint matched")
	}
}

// A zero-priced package must not pass: it means the exit named no price, and the
// tool refuses it too.
func TestPreflightRejectsUnpricedPackage(t *testing.T) {
	terms := `{"version":1,"exit":{"npub":"npub1exit"},"mints":["https://mint.a"],` +
		`"methods":["cashu"],"packages":[{"id":"1gb","bytes":1000000000,"sat":0,"days":30}]}`
	if err := Preflight(terms, "npub1exit", "1gb", []string{"https://mint.a"}); err == nil {
		t.Fatal("unpriced package passed preflight")
	}
}

func TestPreflightRejectsMissingPackageAndNpub(t *testing.T) {
	terms := `{"version":1,"exit":{"npub":"npub1exit"},"mints":["https://mint.a"],"methods":["cashu"],` +
		`"packages":[{"id":"1gb","bytes":1000000000,"sat":500,"days":30}]}`
	if err := Preflight(terms, "", "1gb", []string{"https://mint.a"}); err == nil {
		t.Fatal("accepted an unnamed exit")
	}
	if err := Preflight(terms, "npub1exit", "", []string{"https://mint.a"}); err == nil {
		t.Fatal("accepted an unnamed package")
	}
}
