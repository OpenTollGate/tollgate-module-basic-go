package updatecheck

import "testing"

// The case table is the SPEC. It is ported from the shell comparator's own
// suite (tests/uci-defaults-setup-marker-order_test.sh, CASE_TABLE) so the Go
// implementation cannot drift from the implementation already running at
// install time. Each row is <recorded> <expected> -> <relation>.
//
// Direction matters: OLDER/NEWER are relative to the EXPECTED (published)
// version, so NEWER means the router is ahead of the feed.
func TestVersionRelationTable(t *testing.T) {
	cases := []struct {
		name               string
		recorded, expected string
		want               Relation
	}{
		// equality, including every spelling the router can produce
		{"same version", "v0.6.0-alpha4", "v0.6.0-alpha4", Same},
		{"same version, apk spelling", "0.6.0_alpha4-r0", "v0.6.0-alpha4", Same},
		{"same version, git-describe suffix", "v0.6.0-alpha4-g2796d96", "v0.6.0-alpha4", Same},
		{"same version, suffix on the expected side", "v0.6.0-alpha4", "v0.6.0-alpha4-g2796d96", Same},
		{"same version, one-char sha suffix", "v0.6.0-alpha4-g1", "v0.6.0-alpha4", Same},
		{"same version, short sha suffix", "v0.6.0-alpha4-gabc123", "v0.6.0-alpha4", Same},
		{"same version, sha suffix on a plain release", "v0.6.0-g9364f2e", "v0.6.0", Same},
		{"same version, whitespace and CR", "  v0.6.0\r\n", "v0.6.0", Same},
		{"same version, uppercase V", "V0.6.0", "v0.6.0", Same},
		{"same version, apk revision only", "v0.6.0-r1", "v0.6.0", Same},

		// ordering
		{"older marker", "v0.6.0-alpha4", "v0.6.0-alpha5", Older},
		{"older core", "v0.5.9", "v0.6.0-alpha4", Older},
		{"newer marker", "v0.6.0-alpha5", "v0.6.0-alpha4", Newer},
		{"newer core", "v0.6.1", "v0.6.0-alpha4", Newer},
		{"newer pre-release rung", "v0.6.0-beta1", "v0.6.0-alpha9", Newer},
		{"release outranks its own pre-release", "v0.6.0", "v0.6.0-alpha4", Newer},
		{"widest orderable core field", "999999999.0.0", "v2.0.0", Newer},

		// The rc4-vs-rc10 trap: numeric ordering inside the pre-release. A
		// lexicographic comparison returns NEWER here, which is wrong.
		{"rc10 is newer than rc4", "v0.6.0-rc4", "v0.6.0-rc10", Older},
		{"rc4 is older than rc10", "v0.6.0-rc10", "v0.6.0-rc4", Newer},
		{"rc4 is not rc4-prefixed rc40", "v0.6.0-rc4", "v0.6.0-rc40", Older},
		{"rc ladder", "v0.6.0-rc9", "v0.6.0-rc10", Older},

		// anything unparseable is UNORDERABLE, never equal and never "old"
		{"unsubstituted sentinel", "unsubstituted", "v0.6.0", Unorderable},
		{"quoted marker", `"v0.6.0"`, "v0.6.0", Unorderable},
		{"dev branch build", "main.574.2796d96", "v0.6.0", Unorderable},
		{"dev sentinel", "dev", "v0.6.0", Unorderable},
		{"four-part version", "v0.6.0.1", "v0.6.0", Unorderable},
		{"trailing junk", "v0.6.0-alpha4-extra", "v0.6.0", Unorderable},
		{"describe suffix with non-hex payload", "v0.6.0-alpha4-gXYZ", "v0.6.0-alpha4", Unorderable},
		{"describe suffix with empty payload", "v0.6.0-alpha4-g", "v0.6.0-alpha4", Unorderable},
		{"core field too wide for the shell comparison", "99999999999999999999.0.0", "v2.0.0", Unorderable},
		{"ten-digit core field", "1000000000.0.0", "v2.0.0", Unorderable},
		{"ten-digit pre-release number", "v0.6.0-rc1000000000", "v0.6.0", Unorderable},
		{"unknown pre-release label", "v0.6.0-delta1", "v0.6.0", Unorderable},
		{"empty recorded", "", "v0.6.0", Unorderable},
		{"empty expected", "v0.6.0", "", Unorderable},
		{"both empty", "", "", Unorderable},
		{"underscore spelling that is not a label", "v0.6.0_foo", "v0.6.0", Unorderable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := VersionRelation(tc.recorded, tc.expected); got != tc.want {
				t.Fatalf("VersionRelation(%q, %q) = %s, want %s", tc.recorded, tc.expected, got, tc.want)
			}
		})
	}
}

// The planted-drift trap required by the plan: the two live traps are asserted
// as properties, not as one table row, so a rewrite that reverts to a naive
// comparison fails even if someone "fixes" the table.
func TestPlantedDriftOrderAwareComparison(t *testing.T) {
	// Trap 1: the feed binary embeds v0.6.0-g<hex>. Raw comparison says the
	// router is ahead of itself forever.
	if got := VersionRelation("v0.6.0-g9364f2e", "v0.6.0"); got != Same {
		t.Fatalf("git-describe suffix must normalise away: got %s, want SAME", got)
	}
	// Trap 2: rc4 vs rc10 is numeric, not lexicographic.
	if got := VersionRelation("v0.6.0-rc4", "v0.6.0-rc10"); got != Older {
		t.Fatalf("rc4 must sort before rc10: got %s, want OLDER", got)
	}
	// Trap 3: a pre-release is always older than its own release.
	if got := VersionRelation("v0.6.0-rc6", "v0.6.0"); got != Older {
		t.Fatalf("rc6 must sort before v0.6.0: got %s, want OLDER", got)
	}
	// Trap 4: an unparseable marker must never be SAME.
	if got := VersionRelation("dev", "dev"); got != Unorderable {
		t.Fatalf("dev must be unorderable on both sides: got %s", got)
	}
}

func TestNormalizeVersion(t *testing.T) {
	cases := []struct{ in, want string }{
		{"v0.6.0", "0.6.0"},
		{"V0.6.0", "0.6.0"},
		{" v0.6.0 \r\n", "0.6.0"},
		{"v0.6.0-g9364f2e", "0.6.0"},
		{"v0.6.0-g1", "0.6.0"},
		{"v0.6.0-rc4-g9364f2e", "0.6.0-rc4"},
		{"0.6.0_alpha4-r0", "0.6.0-alpha4"},
		{"v0.6.0-r1", "0.6.0"},
		{"v0.6.0_rc4", "0.6.0-rc4"},
		{"v0.6.0_pre1", "0.6.0-pre1"},
		{"v0.6.0_beta2", "0.6.0-beta2"},
		// A -g with a non-hex or empty payload is NOT a describe suffix and is
		// left in place so it fails to parse rather than being silently dropped.
		{"v0.6.0-gXYZ", "0.6.0-gXYZ"},
		{"v0.6.0-g", "0.6.0-g"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeVersion(tc.in); got != tc.want {
			t.Errorf("NormalizeVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseVersionKey(t *testing.T) {
	k, ok := ParseVersion("0.6.0-rc10")
	if !ok {
		t.Fatal("0.6.0-rc10 must parse")
	}
	want := VersionKey{Major: 0, Minor: 6, Patch: 0, Rank: rankRC, PreNum: 10}
	if k != want {
		t.Fatalf("ParseVersion(0.6.0-rc10) = %+v, want %+v", k, want)
	}

	release, ok := ParseVersion("v0.6.0")
	if !ok || release.Rank != rankRelease {
		t.Fatalf("plain release must rank release: %+v ok=%v", release, ok)
	}
	if !(release.greaterThan(k)) {
		t.Fatal("a plain release must outrank its own pre-release")
	}
}
