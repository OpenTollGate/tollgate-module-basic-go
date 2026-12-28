// Package ingresscheck answers ONE question and nothing else: can this router
// be reached directly from the public internet, and if not, why not?
//
// It is deliberately read-only and side-effect-free, in the same spirit as
// src/updatecheck: it opens no listener, writes no file, runs no process and
// changes no configuration. Its imports are parsed by a test that fails the
// build if that ever stops being true. The reason is not tidiness — a router
// that decides whether it is publicly reachable must not be able to make
// itself publicly reachable, because that decision belongs to the operator and
// to a sibling project (conwrt's ddns/port_forward use cases and
// tollgate-ingress's provider path), not to a diagnostic.
//
// What this package can and cannot know is the whole design:
//
//   - It CAN see the router's own addresses and compare them against what an
//     external observer reports, which is enough to tell "I have a global
//     address" from "I am behind carrier-grade NAT".
//   - It CANNOT create reachability. DDNS is a name, not a route: behind CGNAT
//     the name resolves and nothing can connect. So a state that claims
//     reachability is only ever produced by a COMPLETED probe that actually
//     reached the router from outside.
package ingresscheck

import (
	"fmt"
	"net"
)

// State is the classification of the router's public reachability. It is an
// enum rather than a boolean on purpose: "false" cannot express the difference
// between "no address", "carrier-grade NAT", "blocked inbound" and "not
// checked yet", and those four lead to four different operator actions.
type State string

const (
	// StateDirectV6 / StateDirectV4 mean a global address exists AND a
	// completed external probe reached the router on it.
	StateDirectV6 State = "direct_v6"
	StateDirectV4 State = "direct_v4"

	// StateCGNAT means the router's WAN address is carrier-grade or private
	// while an external observer sees a different public address. The name
	// will resolve; nothing can connect. This is the carrier's NAT, not the
	// operator's router.
	StateCGNAT State = "cgnat"

	// StateNoGlobalAddress means every observed WAN address is link-local,
	// unique-local or private and no public observer address was available.
	StateNoGlobalAddress State = "no_global_address"

	// StateInboundUnverified means a global address exists but no completed
	// external probe has confirmed it. This must never be rendered as
	// reachable.
	StateInboundUnverified State = "inbound_unverified"

	// StateInboundBlocked means a completed external probe did NOT reach the
	// router. Addresses may look perfect; something on the path is dropping
	// the traffic.
	StateInboundBlocked State = "inbound_blocked"

	// StateUnknown means the inputs could not be interpreted (for example an
	// unparseable address). It is never a guess.
	StateUnknown State = "unknown"
)

// Observation is the complete input set. Every field is something the router
// or an external observer can actually measure; there are deliberately no
// fields for policy, configuration or intent.
type Observation struct {
	// WANIPv4 / WANIPv6 are the addresses the router holds on its uplink.
	WANIPv4 string
	WANIPv6 string

	// EchoIPv4 / EchoIPv6 are the public addresses an external observer
	// reports for this router's traffic. Empty means "not consulted", which
	// is not the same as "same as WAN".
	EchoIPv4 string
	EchoIPv6 string

	// ProbeCompleted distinguishes "no probe has run" from "a probe ran and
	// failed". The zero value means no probe has run.
	ProbeCompleted bool

	// ProbeReached is meaningful only when ProbeCompleted is true.
	ProbeReached bool
}

// Status is the result: a state, a human-readable reason, and the single
// boolean a UI is allowed to render. Reachable is true only for a direct
// state backed by a completed successful probe.
type Status struct {
	State     State  `json:"state"`
	Reason    string `json:"reason"`
	Reachable bool   `json:"reachable"`
}

// Diagnose classifies one observation. The order of the checks is the
// contract; see TestDiagnoseClassification.
func Diagnose(obs Observation) Status {
	// 1. A completed probe is the authority, in both directions: it is the
	// only thing that can say "reachable", and a failed one outranks any
	// address that merely looks global.
	if obs.ProbeCompleted {
		if obs.ProbeReached {
			switch {
			case isGlobal(obs.WANIPv6):
				return Status{
					State:     StateDirectV6,
					Reason:    fmt.Sprintf("an external probe reached this router at [%s]", obs.WANIPv6),
					Reachable: true,
				}
			case isGlobal(obs.WANIPv4):
				return Status{
					State:     StateDirectV4,
					Reason:    fmt.Sprintf("an external probe reached this router at %s", obs.WANIPv4),
					Reachable: true,
				}
			}
			// A probe cannot have reached a router with no global address;
			// the input is inconsistent, so say so rather than pick a side.
			return Status{
				State:  StateUnknown,
				Reason: "a probe reported success but the router holds no global address, so the result cannot be trusted",
			}
		}
		return Status{
			State: StateInboundBlocked,
			Reason: fmt.Sprintf(
				"an external probe could not reach this router (WAN %s): inbound traffic is blocked somewhere on the path, which is usually the carrier or an upstream firewall",
				describeAddresses(obs)),
		}
	}

	// 2. No probe. Interpret the addresses as far as they can be interpreted —
	// and never further.
	v4 := parse(obs.WANIPv4)
	v6 := parse(obs.WANIPv6)
	if obs.WANIPv4 != "" && v4 == nil {
		return Status{
			State:  StateUnknown,
			Reason: fmt.Sprintf("the router's WAN IPv4 address %q could not be interpreted", obs.WANIPv4),
		}
	}
	if obs.WANIPv6 != "" && v6 == nil {
		return Status{
			State:  StateUnknown,
			Reason: fmt.Sprintf("the router's WAN IPv6 address %q could not be interpreted", obs.WANIPv6),
		}
	}

	// Carrier-grade or private WAN address while an external observer sees a
	// different public address: the carrier (or an upstream router) is doing
	// the NAT. This is the case that makes DDNS useless on its own.
	echoV4 := parse(obs.EchoIPv4)
	echoV6 := parse(obs.EchoIPv6)
	if cgnat := cgnatVerdict(v4, echoV4); cgnat != nil {
		return *cgnat
	}
	if cgnat := cgnatVerdict(v6, echoV6); cgnat != nil {
		return *cgnat
	}

	// 3. No global address at all.
	if !isGlobal(obs.WANIPv4) && !isGlobal(obs.WANIPv6) {
		return Status{
			State: StateNoGlobalAddress,
			Reason: fmt.Sprintf(
				"this router holds no global address (WAN %s): there is nothing for a public name to point at",
				describeAddresses(obs)),
		}
	}

	// 4. A global address, but nothing has verified it from outside.
	return Status{
		State: StateInboundUnverified,
		Reason: fmt.Sprintf(
			"this router holds a global address (WAN %s) but no external probe has confirmed it is reachable; a name will resolve and may not connect",
			describeAddresses(obs)),
	}
}

// cgnatVerdict reports a CGNAT classification when the router's address is
// non-global (carrier-grade or private) and an external observer sees a
// different public address. It returns nil when the situation is not that.
func cgnatVerdict(wan, echo net.IP) *Status {
	if wan == nil || echo == nil || isGlobalIP(wan) || !isGlobalIP(echo) {
		return nil
	}
	if wan.Equal(echo) {
		return nil
	}
	s := Status{
		State: StateCGNAT,
		Reason: fmt.Sprintf(
			"this router is behind carrier-grade or upstream NAT: its WAN address is %s but the internet sees %s. A dynamic-DNS name will resolve and no inbound connection can reach it — ask the ISP for a public address, or use a relay",
			wan, echo),
	}
	return &s
}

func parse(s string) net.IP {
	if s == "" {
		return nil
	}
	return net.ParseIP(s)
}

// isGlobal reports whether the string is an address that can carry inbound
// traffic from the public internet. Link-local, unique-local, loopback,
// private, carrier-grade (RFC 6598) and unspecified addresses cannot.
func isGlobal(s string) bool {
	return isGlobalIP(parse(s))
}

// isGlobalIP is the parsed-address form used internally.
func isGlobalIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsPrivate() || ip.IsMulticast() {
		return false
	}
	// RFC 6598 shared address space (100.64.0.0/10) is what carriers use for
	// CGNAT. Go's IsPrivate does not cover it.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return false
	}
	return true
}

func describeAddresses(obs Observation) string {
	v4, v6 := obs.WANIPv4, obs.WANIPv6
	switch {
	case v4 != "" && v6 != "":
		return v4 + ", " + v6
	case v4 != "":
		return v4
	case v6 != "":
		return v6
	default:
		return "none"
	}
}
