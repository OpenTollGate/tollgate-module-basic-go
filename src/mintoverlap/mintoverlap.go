package mintoverlap

import (
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Normalise reduces a mint URL to a comparable form.
//
// Mint URLs are operator-typed and the same mint is written many ways:
// "https://Mint.Example", "https://mint.example/", "https://mint.example:443".
// Comparing raw strings would report two implementations as disjoint when they
// agree, which is the exact mistake this package exists to prevent. Trailing
// slashes and the default port are dropped and the host is lowercased.
func Normalise(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return u.Scheme + "://" + host + strings.TrimSuffix(u.EscapedPath(), "/")
}

// Set is one implementation's default mints, with the acceptance rule it
// applies. The rule is recorded because a shared URL is not a shared
// agreement: an implementation may accept a mint only as a buyer, only as a
// seller, or both.
type Set struct {
	// Implementation names the stakeholder, e.g. "tollgate-module-basic-go".
	Implementation string
	// Mints are the defaults as the implementation ships them.
	Mints []string
	// Rule describes how these mints are used, in the implementation's own
	// terms. Empty means the implementation does not say.
	Rule string
	// ShipsDefaults is false when the implementation requires the operator to
	// configure mints. That is a different fact from "ships an empty list".
	ShipsDefaults bool
}

// normalised returns the de-duplicated, sorted, normalised set.
func (s Set) normalised() []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(s.Mints))
	for _, m := range s.Mints {
		n := Normalise(m)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Overlap is the result of comparing two implementations' defaults.
type Overlap struct {
	// Shared lists the mints both ship, normalised and sorted.
	Shared []string
	// OnlyA and OnlyB are the mints exclusive to each side.
	OnlyA, OnlyB []string
	// Comparable is false when one side ships no defaults at all, in which
	// case "no overlap" would be a misleading way to describe it.
	Comparable bool
	// Note explains a non-comparable result.
	Note string
}

// Count is how many mints the two implementations share.
func (o Overlap) Count() int { return len(o.Shared) }

// Compare reports the overlap between two implementations' defaults.
//
// It refuses to report a bare zero when one side ships no defaults: "these two
// implementations share nothing" and "one of them ships nothing to share" are
// different findings, and only the first is a design problem to fix.
func Compare(a, b Set) Overlap {
	if !a.ShipsDefaults || !b.ShipsDefaults {
		var who string
		switch {
		case !a.ShipsDefaults && !b.ShipsDefaults:
			who = "neither implementation ships default mints"
		case !a.ShipsDefaults:
			who = a.Implementation + " ships no default mints"
		default:
			who = b.Implementation + " ships no default mints"
		}
		return Overlap{Comparable: false, Note: who + "; overlap is undefined until both ship defaults"}
	}
	an, bn := a.normalised(), b.normalised()
	inB := make(map[string]bool, len(bn))
	for _, m := range bn {
		inB[m] = true
	}
	inA := make(map[string]bool, len(an))
	for _, m := range an {
		inA[m] = true
	}
	o := Overlap{Comparable: true}
	for _, m := range an {
		if inB[m] {
			o.Shared = append(o.Shared, m)
		} else {
			o.OnlyA = append(o.OnlyA, m)
		}
	}
	for _, m := range bn {
		if !inA[m] {
			o.OnlyB = append(o.OnlyB, m)
		}
	}
	return o
}

// Substantial reports whether the overlap is large enough to matter, judged by
// the smaller of the two default sets.
//
// The threshold is a policy, not a fact, so it is a parameter. "At least one
// shared mint" is the floor below which no payment can flow at all; a fraction
// lets an operator ask for more than the bare minimum.
func Substantial(a, b Set, atLeastFraction float64) bool {
	o := Compare(a, b)
	if !o.Comparable || o.Count() == 0 {
		return false
	}
	if atLeastFraction <= 0 {
		return true
	}
	small := len(a.normalised())
	if n := len(b.normalised()); n < small {
		small = n
	}
	if small == 0 {
		return false
	}
	return float64(o.Count())/float64(small) >= atLeastFraction
}
