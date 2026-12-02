package fipspurchase

import (
	"encoding/json"
	"strings"
)

// Terms is the part of an exit's answer this package needs before any money is
// offered. Field names are the exit's own, as printed by `fips-exit-pay terms
// --json` (payd/client/src/lib.rs: `version`, `exit.npub`, `mints`, `methods`,
// `packages[].{id,bytes,sat,days}`).
type Terms struct {
	Version int `json:"version"`
	Exit    struct {
		Npub string `json:"npub"`
	} `json:"exit"`
	Mints    []string `json:"mints"`
	Methods  []string `json:"methods"`
	Packages []struct {
		ID    string `json:"id"`
		Bytes int64  `json:"bytes"`
		Sat   int64  `json:"sat"`
		Days  int64  `json:"days"`
	} `json:"packages"`
}

// TermsVersion is the only terms schema this code understands. The tool refuses
// any other, and so must we: an unknown terms schema cannot be priced safely.
const TermsVersion = 1

// ParseTerms reads an exit's terms answer. A version we do not know is an error,
// never a guess.
func ParseTerms(raw string) (Terms, error) {
	var t Terms
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return Terms{}, err
	}
	if t.Version != TermsVersion {
		return Terms{}, &PreflightError{Why: "terms are of a kind this code does not know"}
	}
	return t, nil
}

// PreflightError explains a refusal in words an operator can act on.
type PreflightError struct{ Why string }

func (e *PreflightError) Error() string { return "fipspurchase: " + e.Why }

// Preflight decides, before anything is offered, whether this purchase can
// possibly settle. Each check exists because paying for it would strand value:
//
//   - the terms must be a schema we understand, or the price is meaningless
//   - the exit answering must be the exit we named, or we are paying a stranger
//   - the package must be sold, and at a positive price
//   - at least one mint the exit accepts must be a mint we hold, or the token is
//     worthless to that exit however valid it is
//
// The mint check is the one that stops a customer's good token being spent at an
// exit that cannot use it.
func Preflight(raw, exitNpub, wantPackage string, acceptedMints []string) error {
	t, err := ParseTerms(raw)
	if err != nil {
		return err
	}
	if exitNpub == "" {
		return &PreflightError{Why: "no exit npub"}
	}
	if t.Exit.Npub != exitNpub {
		return &PreflightError{Why: "who answers says it is another exit"}
	}
	if wantPackage == "" {
		return &PreflightError{Why: "no package named"}
	}
	var price int64
	found := false
	for _, p := range t.Packages {
		if p.ID == wantPackage {
			found = true
			price = p.Sat
			break
		}
	}
	if !found {
		return &PreflightError{Why: "the exit sells no package " + wantPackage}
	}
	if price <= 0 {
		return &PreflightError{Why: "the exit names no price for " + wantPackage}
	}
	if !offersMethod(t.Methods, "cashu") {
		return &PreflightError{Why: "the exit does not take cashu just now"}
	}
	if !mintsOverlap(t.Mints, acceptedMints) {
		return &PreflightError{Why: "no mint in common: the exit accepts none we hold"}
	}
	return nil
}

func cutScheme(u string) (scheme, rest string, ok bool) {
	i := strings.Index(u, "://")
	if i <= 0 {
		return "", "", false
	}
	return u[:i], u[i+3:], true
}

func splitHostPath(rest string) (host, path string) {
	if i := strings.Index(rest, "/"); i >= 0 {
		return rest[:i], rest[i:]
	}
	return rest, ""
}

func offersMethod(methods []string, want string) bool {
	for _, m := range methods {
		if m == want {
			return true
		}
	}
	return false
}

// mintsOverlap compares canonicalised URLs, because two spellings of one mint are
// one mint (#375/#480 in the Go wallet's history is the same class of bug).
func mintsOverlap(exitMints, accepted []string) bool {
	for _, a := range exitMints {
		for _, b := range accepted {
			if canonicalMint(a) != "" && canonicalMint(a) == canonicalMint(b) {
				return true
			}
		}
	}
	return false
}

// canonicalMint normalises scheme case, host case, a default port and a trailing
// slash. It does not invent a scheme: an entry with no scheme is unusable and
// returns empty rather than being guessed into one.
func canonicalMint(u string) string {
	if u == "" {
		return ""
	}
	scheme, rest, ok := cutScheme(u)
	if !ok {
		return ""
	}
	host, path := splitHostPath(rest)
	if host == "" {
		return ""
	}
	// A default port is the same mint as no port.
	host = strings.ToLower(host)
	host = strings.TrimSuffix(host, ":443")
	host = strings.TrimSuffix(host, ":80")
	return strings.ToLower(scheme) + "://" + host + strings.TrimSuffix(path, "/")
}
