// Package updatecheck answers one question for the operator: "is the release
// channel carrying something newer than what this router runs?"
//
// It DETECTS AND REPORTS. It does not install, restart, reload a service,
// persist anything, or open a listener. That boundary is structural, not a
// convention: the package's import set is fenced by a test
// (TestPackageImportsNothingThatCanWriteOrListen), so it cannot reach the
// filesystem, exec, or a listening socket. Applying an update is a separate,
// gated change (see docs/architecture/update-check-decision.md).
//
// The version comparison is PORTED from the shell comparator that already runs
// at install time (packaging/files/etc/uci-defaults/99-tollgate-setup,
// normalize_version / version_key / version_relation) rather than reinvented.
// Two live traps make a naive implementation wrong in a way that never
// self-corrects:
//
//   - feed binaries embed a v0.6.0-g<hex> describe suffix, so a raw comparison
//     reports every router as ahead of itself, forever;
//   - rc4 vs rc10 is numeric, and a lexicographic comparison orders them
//     backwards.
//
// Anything that does not parse as a release marker is UNORDERABLE and is
// reported as `unknown`, never as "up to date". A checker that silently says
// "up to date" forever is worse than no checker at all.
package updatecheck

import (
	"strconv"
	"strings"
)

// FeedURL is the release source. It is the repository the packaging paths
// designate as the shipping authority, it needs no auth, and its atom feed has
// no rate limit (the JSON releases API is 60 requests/hour/IP — a trap for the
// obvious implementation on a fleet behind one NAT).
const FeedURL = "https://github.com/FreedomTechFeed/packages/releases.atom"

// The two operator-selectable channels (D1: one axis, two values; the
// configured channel is the one compared against, the other is not fetched).
const (
	ChannelStable = "stable"
	ChannelAlpha  = "alpha"
)

// Relation is the verdict of comparing a recorded version against an expected
// one. The names match the shell comparator's output so the two
// implementations can be cross-checked by eye and by test.
type Relation string

const (
	Same        Relation = "SAME"
	Older       Relation = "OLDER"
	Newer       Relation = "NEWER"
	Unorderable Relation = "UNORDERABLE"
)

func (r Relation) String() string { return string(r) }

// Pre-release ranks. A plain release ranks above every pre-release of its own
// core version, which is what "v0.6.0 is newer than v0.6.0-rc6" means.
const (
	rankPre = iota
	rankAlpha
	rankBeta
	rankRC
	rankRelease
)

// maxComponentDigits mirrors MAX_VERSION_COMPONENT_DIGITS in the shell
// script. The bound exists there because shell arithmetic is width-bounded; it
// is kept here so the two implementations agree on what is orderable at all.
// Nine digits (max 999999999) is beyond any real version component.
const maxComponentDigits = 9

// VersionKey is the orderable form of a version marker.
//
// The plan describes the rc4/rc10 fix as "split rc4 into rc.4"; this is the
// same normalisation carried one step further — the pre-release label becomes
// Rank and its number becomes PreNum, so the ordering is numeric by
// construction and no intermediate string needs to exist.
type VersionKey struct {
	Major  uint64
	Minor  uint64
	Patch  uint64
	Rank   int
	PreNum uint64
}

func (k VersionKey) greaterThan(o VersionKey) bool {
	if k.Major != o.Major {
		return k.Major > o.Major
	}
	if k.Minor != o.Minor {
		return k.Minor > o.Minor
	}
	if k.Patch != o.Patch {
		return k.Patch > o.Patch
	}
	if k.Rank != o.Rank {
		return k.Rank > o.Rank
	}
	return k.PreNum > o.PreNum
}

// NormalizeVersion applies, in order, the same rewrites as normalize_version:
// first line only, no carriage returns, trimmed, no leading v/V, no trailing
// git-describe -g<hex> suffix, no trailing package revision -r<N>, and the apk
// underscore spellings of the pre-release labels converted to hyphens.
//
// A -g suffix whose payload is empty or not hexadecimal is NOT a describe
// suffix and is deliberately left in place: it then fails to parse, which
// fails toward "unknown" rather than silently dropping an unknown tail.
func NormalizeVersion(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.TrimSpace(s)
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		s = s[1:]
	}
	s = stripDescribeSuffix(s)
	s = stripRevisionSuffix(s)
	for _, pair := range [][2]string{
		{"_alpha", "-alpha"},
		{"_beta", "-beta"},
		{"_rc", "-rc"},
		{"_pre", "-pre"},
	} {
		s = strings.ReplaceAll(s, pair[0], pair[1])
	}
	return s
}

func stripDescribeSuffix(s string) string {
	idx := strings.LastIndex(s, "-g")
	if idx < 0 || idx+2 >= len(s) {
		return s
	}
	payload := s[idx+2:]
	for i := 0; i < len(payload); i++ {
		c := payload[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return s
		}
	}
	return s[:idx]
}

func stripRevisionSuffix(s string) string {
	idx := strings.LastIndex(s, "-r")
	if idx < 0 || idx+2 >= len(s) {
		return s
	}
	payload := s[idx+2:]
	for i := 0; i < len(payload); i++ {
		if payload[i] < '0' || payload[i] > '9' {
			return s
		}
	}
	return s[:idx]
}

// ParseVersion normalises and then parses a marker into an orderable key. It
// reports false for anything that is not a release marker, including the dev
// sentinel, <branch>.<height>.<sha> dev builds, quoted values and four-part
// versions.
func ParseVersion(s string) (VersionKey, bool) {
	v := NormalizeVersion(s)
	if v == "" {
		return VersionKey{}, false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		ok := c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '-'
		if !ok {
			return VersionKey{}, false
		}
	}
	if strings.Count(v, ".") < 2 {
		return VersionKey{}, false
	}

	major := v[:strings.IndexByte(v, '.')]
	rest := v[strings.IndexByte(v, '.')+1:]
	minor := rest[:strings.IndexByte(rest, '.')]
	tail := rest[strings.IndexByte(rest, '.')+1:]

	patch := tail
	pre := ""
	if i := strings.IndexByte(tail, '-'); i >= 0 {
		patch = tail[:i]
		pre = tail[i+1:]
		if pre == "" {
			return VersionKey{}, false
		}
	}

	maj, ok := numericComponent(major)
	if !ok {
		return VersionKey{}, false
	}
	min, ok := numericComponent(minor)
	if !ok {
		return VersionKey{}, false
	}
	pat, ok := numericComponent(patch)
	if !ok {
		return VersionKey{}, false
	}

	key := VersionKey{Major: maj, Minor: min, Patch: pat, Rank: rankRelease}
	if pre != "" {
		label, digits := splitPreLabel(pre)
		switch label {
		case "pre":
			key.Rank = rankPre
		case "alpha":
			key.Rank = rankAlpha
		case "beta":
			key.Rank = rankBeta
		case "rc":
			key.Rank = rankRC
		default:
			return VersionKey{}, false
		}
		if digits != "" {
			n, ok := numericComponent(digits)
			if !ok {
				return VersionKey{}, false
			}
			key.PreNum = n
		}
	}
	return key, true
}

func splitPreLabel(pre string) (label, digits string) {
	for _, candidate := range []string{"pre", "alpha", "beta", "rc"} {
		if strings.HasPrefix(pre, candidate) {
			return candidate, pre[len(candidate):]
		}
	}
	return "", ""
}

func numericComponent(s string) (uint64, bool) {
	if s == "" || len(s) > maxComponentDigits {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// VersionRelation compares a recorded version against an expected (published)
// one. OLDER/NEWER are relative to the expected side, so NEWER means the
// router is ahead of the feed. If either side is not a release marker the
// verdict is Unorderable and the caller must report `unknown`.
func VersionRelation(recorded, expected string) Relation {
	rec, ok := ParseVersion(recorded)
	if !ok {
		return Unorderable
	}
	exp, ok := ParseVersion(expected)
	if !ok {
		return Unorderable
	}
	if rec.greaterThan(exp) {
		return Newer
	}
	if exp.greaterThan(rec) {
		return Older
	}
	return Same
}
