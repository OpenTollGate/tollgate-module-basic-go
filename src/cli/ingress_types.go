package cli

import (
	"fmt"
	"strings"
)

// IngressStatus is the ingress block carried by `tollgate ingress status`.
//
// It is a report, not a configuration surface: nothing here enables a forward,
// writes uci or issues a certificate. `reachable` is true ONLY when a completed
// external probe actually reached this router — a state that merely looks
// public (a global address with no probe, or one behind carrier-grade NAT) must
// never render as reachable, which is why the field exists separately from the
// state rather than being inferred from it.
type IngressStatus struct {
	State     string `json:"state"`
	Reason    string `json:"reason"`
	Reachable bool   `json:"reachable"`
}

// ingressSummary renders one human-readable line for `tollgate ingress status`.
//
// The rendering rules are the point of this function, so they live in one
// place: an unknown or unverified state says what is missing and what would
// resolve it, and only a completed successful probe is described as reachable.
func ingressSummary(s IngressStatus) string {
	switch s.State {
	case "direct_v6", "direct_v4":
		if s.Reachable {
			return "reachable: " + s.Reason
		}
		// A direct state with reachable=false is an inconsistent input; say
		// so rather than presenting it as reachable.
		return "reachable state without a verified probe (this is a bug): " + s.Reason
	case "cgnat":
		return "NOT reachable from the internet: " + s.Reason
	case "inbound_blocked":
		return "NOT reachable from the internet: " + s.Reason
	case "no_global_address":
		return "NOT reachable from the internet: " + s.Reason
	case "inbound_unverified":
		return "not yet verified: " + s.Reason
	default:
		if strings.TrimSpace(s.Reason) == "" {
			return "ingress status unknown"
		}
		return fmt.Sprintf("ingress status unknown: %s", s.Reason)
	}
}
