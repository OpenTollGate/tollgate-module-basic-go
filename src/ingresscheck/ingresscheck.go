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
	//
	// But only when NEITHER family holds a global address. A dual-stack router
	// behind carrier-grade IPv4 can still hold a global IPv6 that carries
	// inbound traffic, and telling that operator "no inbound connection can
	// reach it" is a confident falsehood — the same defect class as reporting
	// a documentation address as global. When one family is globally
	// addressed the honest answer is inbound_unverified: a name may work, and
	// nothing has confirmed it.
	echoV4 := parse(obs.EchoIPv4)
	echoV6 := parse(obs.EchoIPv6)
	anyGlobal := isGlobal(obs.WANIPv4) || isGlobal(obs.WANIPv6)
	if !anyGlobal {
		if cgnat := cgnatVerdict(v4, echoV4); cgnat != nil {
			return *cgnat
		}
		if cgnat := cgnatVerdict(v6, echoV6); cgnat != nil {
			return *cgnat
		}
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
// private, carrier-grade (RFC 6598), documentation and other non-routable
// addresses cannot.
func isGlobal(s string) bool {
	return isGlobalIP(parse(s))
}

// isGlobalIP is the parsed-address form used internally.
//
// The non-obvious part is the v4-mapped case: net.IP keeps a mapped address as
// 16 bytes, and several of Go's predicates answer differently for the mapped
// and the 4-byte form, so every IPv4 range test below runs on To4() rather than
// on the raw value. A carrier-grade or documentation address hidden in a mapped
// form would otherwise be reported as globally reachable.
func isGlobalIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsPrivate() || ip.IsMulticast() ||
		ip.IsInterfaceLocalMulticast() {
		return false
	}

	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0: // 0.0.0.0/8 "this network" — never routable
			return false
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127: // RFC 6598 carrier-grade NAT
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0 &&
			!(v4[3] == 9 || v4[3] == 10):
			// 192.0.0.0/24 IETF protocol assignments, EXCEPT 192.0.0.9/32
			// (PCP anycast) and 192.0.0.10/32 (TURN anycast), which IANA lists
			// as globally reachable. They are unreachable in practice as a WAN
			// address, but "I could not think of a case" is not the same as
			// "not routable", and this package's whole job is that distinction.
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 2: // 192.0.2.0/24 TEST-NET-1 (documentation)
			return false
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100: // 198.51.100.0/24 TEST-NET-2 (documentation)
			return false
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113: // 203.0.113.0/24 TEST-NET-3 (documentation)
			return false
		case v4[0] == 192 && v4[1] == 88 && v4[2] == 99: // 192.88.99.0/24 6to4 relay anycast (deprecated)
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // 198.18.0.0/15 benchmarking
			return false
		case v4[0] >= 240: // 240.0.0.0/4 reserved (includes 255.255.255.255 broadcast)
			return false
		}
		return true
	}

	// IPv6. Only the global-unicast range 2000::/3 can carry traffic on the
	// public internet, and Go's IsGlobalUnicast is NOT that range: it is also
	// true for the discard prefix (100::/64), Teredo (2001::/32), NAT64,
	// IPv4-translated (::ffff:0:0/96), ORCHID and unallocated space (5f00::/8).
	// Enforcing 2000::/3 as the base rule is what keeps the special cases below
	// from having to be enumerated one by one — and a comment claiming the rule
	// while the code applies a weaker one is exactly how the earlier rounds'
	// misses got in.
	if len(ip) != net.IPv6len || !ip.IsGlobalUnicast() {
		return false
	}
	if !inGlobalUnicastRange(ip) {
		return false
	}
	if isIPv6Documentation(ip) {
		return false
	}
	if isIPv6NonRoutablePrefix(ip) {
		return false
	}
	return true
}

// inGlobalUnicastRange reports whether ip is inside 2000::/3, the only IPv6
// range allocated for global unicast. Everything outside it — including the
// ranges Go still calls global unicast — can never carry inbound traffic from
// the public internet.
func inGlobalUnicastRange(ip net.IP) bool {
	v6 := ip.To16()
	if v6 == nil {
		return false
	}
	return v6[0]&0xe0 == 0x20
}

// isIPv6NonRoutablePrefix rejects the prefixes INSIDE 2000::/3 that are
// formally global unicast (so Go's IsGlobalUnicast is true) but can never carry
// traffic to this router: Teredo, benchmarking, ORCHID/ORCHIDv2 and the RFC
// 9637 documentation prefix. 6to4 is separate because it is only dead when it
// wraps a non-global IPv4 address.
//
// These are expressed as CIDR tables rather than hand-written byte arithmetic.
// That is not style: the byte form got the /28 and /48 boundaries wrong in five
// consecutive review rounds — a prefix check written as `v6[3] == 0x10` reads
// like the start of 2001:10::/28 and is in fact a /32 check, so 2001:11::1
// through 2001:1f::1 were reported as publicly reachable. A prefix string
// cannot be mis-masked, and these are testable as literal ranges.
var ipv6NonRoutableCIDRs = []string{
	"2001::/32",    // Teredo (RFC 4380)
	"2001:2::/48",  // benchmarking
	"2001:10::/28", // ORCHID (deprecated)
	"2001:20::/28", // ORCHIDv2
	"3fff::/20",    // documentation (RFC 9637, 2024)
}

func isIPv6NonRoutablePrefix(ip net.IP) bool {
	v6 := ip.To16()
	if v6 == nil {
		return false
	}
	if v6[0] == 0x20 && v6[1] == 0x02 { // 2002::/16 6to4
		// 6to4 embeds an IPv4 address in bytes 2..5. If that address is not
		// itself globally routable the whole prefix carries no traffic.
		embedded := net.IPv4(v6[2], v6[3], v6[4], v6[5])
		return !isGlobalIP(embedded)
	}
	for _, cidr := range ipv6NonRoutableCIDRs {
		_, block, err := net.ParseCIDR(cidr)
		if err != nil {
			continue
		}
		if block.Contains(v6) {
			return true
		}
	}
	return false
}

// isIPv6Documentation reports whether ip is inside 2001:db8::/32, the IPv6
// documentation prefix. Go's IsGlobalUnicast is true for it, but no network
// routes it, so treating it as reachable is the silent-wrong answer.
func isIPv6Documentation(ip net.IP) bool {
	v6 := ip.To16()
	if v6 == nil {
		return false
	}
	return v6[0] == 0x20 && v6[1] == 0x01 && v6[2] == 0x0d && v6[3] == 0xb8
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
