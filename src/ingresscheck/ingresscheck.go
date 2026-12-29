// Package ingresscheck answers one question for the operator: can this router
// be reached directly from the outside, or is the line behind carrier NAT?
//
// It DIAGNOSES AND REPORTS. It does not open a listener, install a firewall
// rule, write uci, touch the wallet, or serve anything on :2121. That boundary
// is structural rather than a convention: the package's own import set is
// fenced by TestPackageImportsNothingThatCanWriteOrListen, so a later patch
// that "just" applies the forward fails a test instead of shipping. Publishing
// a service is a separate, gated change (see docs/ingress-reachability.md).
//
// The verdict is an explicit state, never a boolean, because "we could not
// tell" and "no" are different answers to an operator:
//
//	direct_v4            a public IPv4 exists, the external echo agrees, and a
//	                     completed probe connected back over it
//	direct_v6            the same for a global-scope IPv6 address
//	cgnat                the WAN address is RFC 6598 shared space, or a private
//	                     address the external echo contradicts
//	no_global_address    only ULA, link-local or private addresses exist
//	inbound_unverified   an address exists but no external probe has completed
//	inbound_blocked      a completed probe says the inbound connection failed
//	unknown              the question cannot be answered from what was read
//
// The one hard rule, enforced by test and stated again in the doc: a reachable
// verdict requires a COMPLETED EXTERNAL PROBE. A successful bind, a configured
// forward or a plausible-looking address must never produce one.
package ingresscheck

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
)

// State is the classification of the line. It is a string type so it crosses
// JSON as a readable word rather than an integer nobody can decode.
type State string

const (
	StateDirectV4          State = "direct_v4"
	StateDirectV6          State = "direct_v6"
	StateCGNAT             State = "cgnat"
	StateNoGlobalAddress   State = "no_global_address"
	StateInboundUnverified State = "inbound_unverified"
	StateInboundBlocked    State = "inbound_blocked"
	StateUnknown           State = "unknown"
)

// Reachable reports whether this state claims the router can be reached from
// the outside. Exactly the two direct states do, and that is the whole list:
// a new state is unreachable until it is added here on purpose.
func (s State) Reachable() bool {
	return s == StateDirectV4 || s == StateDirectV6
}

// Verdict is one answer. It carries the state, whether that state claims
// reachability, and the reason in words — a state nobody can act on because it
// does not say why is not an answer.
type Verdict struct {
	State     State  `json:"state"`
	Reachable bool   `json:"reachable"`
	Reason    string `json:"reason"`
}

// Echo is the address an external service reports seeing this router on. It is
// evidence about the address, not about the inbound path: a line can echo the
// router's own public address and still drop every inbound connection.
type Echo struct {
	IPv4 string `json:"ipv4,omitempty"`
	IPv6 string `json:"ipv6,omitempty"`
}

// ProbeResult is the outcome of an inbound connection attempt made from
// outside this router, by a sibling component that owns the external probe.
//
// Completed is what separates evidence from absence: a zero-valued
// ProbeResult means nothing was ever supplied, and it must never be read as a
// probe that ran and failed. Only a result with Completed true may move the
// verdict to a reachable state or to inbound_blocked.
type ProbeResult struct {
	Completed bool   `json:"completed"`
	InboundOK bool   `json:"inbound_ok"`
	Reason    string `json:"reason,omitempty"`
}

// ExternalState is the on-disk record of everything the router cannot learn
// about itself: the address echo and the inbound probe. It is written by the
// sibling that runs the probe; this package only reads it.
type ExternalState struct {
	Echo  *Echo        `json:"echo,omitempty"`
	Probe *ProbeResult `json:"probe,omitempty"`
}

// ParseExternalState decodes the external record. Absent input (nil or empty)
// is legal and means "nothing external has run yet" — the common state on a
// router that has never opted in. Malformed input is an error: silently reading
// a corrupt record as "no probe" would report unverified where the operator
// supplied a real failure.
func ParseExternalState(data []byte) (ExternalState, error) {
	var state ExternalState
	if len(strings.TrimSpace(string(data))) == 0 {
		return state, nil
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return ExternalState{}, fmt.Errorf("parse the external ingress record: %w", err)
	}
	return state, nil
}

// Input combines the collected addresses with this external record.
func (e ExternalState) Input(f Facts) Input {
	return f.Input(e)
}

// Facts are the addresses collected from the router itself.
type Facts struct {
	// WAN4 and WAN6 are the addresses of the WAN interfaces, as read.
	WAN4 []string
	WAN6 []string
	// Unreadable names the interfaces that did not answer. It is reported so a
	// router whose uplink could not be read is visibly that, rather than
	// silently a router with no address.
	Unreadable []string
}

// Input is everything the classifier is allowed to look at.
//
// BindSucceeded and ForwardConfigured are deliberately unread. They are part
// of the input so the rule "a bind or a forward is not evidence of
// reachability" is an assertion over the type rather than a convention about
// which fields exist.
type Input struct {
	WAN4 []string
	WAN6 []string

	Echo  *Echo
	Probe *ProbeResult

	BindSucceeded     bool
	ForwardConfigured bool
}

// Input combines the collected addresses with the external record.
func (f Facts) Input(ext ExternalState) Input {
	return Input{
		WAN4:  f.WAN4,
		WAN6:  f.WAN6,
		Echo:  ext.Echo,
		Probe: ext.Probe,
	}
}

// sharedV4 is RFC 6598 carrier-grade NAT space. It is global unicast by every
// address-type test in the standard library, which is exactly why a naive
// implementation calls a CGNAT line directly reachable.
var sharedV4 = netip.MustParsePrefix("100.64.0.0/10")

// Classify turns collected facts into a verdict. It is pure: no clock, no
// filesystem, no network, no router.
func Classify(in Input) Verdict {
	addrs := classifyAddresses(in)

	if !addrs.any {
		return Verdict{
			State:  StateUnknown,
			Reason: "no readable WAN address: the uplink could not be read, so nothing can be classified",
		}
	}

	if in.Probe != nil && in.Probe.Completed && !in.Probe.InboundOK {
		return Verdict{
			State:  StateInboundBlocked,
			Reason: probeReason("a completed inbound probe failed", in.Probe),
		}
	}

	// A completed, echo-confirmed direct verdict in EITHER family wins over the
	// v4 cgnat diagnosis. Dual-stack CGNAT lines (DS-Lite) are common: the v4
	// side is carrier-NAT'd while a native global IPv6 is genuinely reachable,
	// and reporting "no inbound connection can be published on this line" for
	// such a line is simply false. Only the v4 side is diagnosed as NAT'd; the
	// reachable address is the v6 one the probe confirmed.
	//
	// Note what this does NOT do: it does not let a probe alone (no agreeing
	// echo) outrank cgnat, and it does not weaken the "a bind or a forward is
	// not evidence" rule — both direct branches still require a completed,
	// successful probe AND an echo naming the address.
	if in.Probe != nil && in.Probe.Completed && in.Probe.InboundOK {
		if addrs.globalV6 != "" && echoAgrees(addrs.globalV6, in.Echo, true) {
			return Verdict{
				State:     StateDirectV6,
				Reachable: true,
				Reason: fmt.Sprintf("the external echo agrees on %s and a completed probe connected back over it",
					addrs.globalV6),
			}
		}
		if addrs.globalV4 != "" && echoAgrees(addrs.globalV4, in.Echo, false) {
			return Verdict{
				State:     StateDirectV4,
				Reachable: true,
				Reason: fmt.Sprintf("the external echo agrees on %s and a completed probe connected back over it",
					addrs.globalV4),
			}
		}
	}

	// No direct verdict survived, so the v4 NAT diagnosis is the answer: a line
	// whose only addresses are shared or contradicted private space cannot be
	// published on at all. Say so and stop.
	if addrs.sharedV4 != "" {
		return Verdict{
			State: StateCGNAT,
			Reason: fmt.Sprintf("the WAN address %s is RFC 6598 shared space (100.64.0.0/10): the carrier NATs it, "+
				"so no inbound connection can be published on this line", addrs.sharedV4),
		}
	}
	if addrs.privateV4 != "" && echoContradicts(addrs.privateV4, in.Echo) {
		return Verdict{
			State: StateCGNAT,
			Reason: fmt.Sprintf("the WAN address is %s but the outside sees a different address: the line is behind "+
				"carrier-grade NAT, so no inbound connection can be published", addrs.privateV4),
		}
	}

	if addrs.globalV4 == "" && addrs.globalV6 == "" {
		return Verdict{
			State: StateNoGlobalAddress,
			Reason: fmt.Sprintf("the WAN interfaces carry no global address (read: %s): only private, "+
				"link-local, documentation or ULA addresses exist", addrs.summary()),
		}
	}

	if in.Probe == nil || !in.Probe.Completed {
		return Verdict{
			State: StateInboundUnverified,
			Reason: fmt.Sprintf("the WAN interface carries %s, but no completed inbound probe has been supplied: "+
				"an address is not evidence that inbound connections arrive", addrs.globalSummary()),
		}
	}

	return Verdict{
		State: StateUnknown,
		Reason: fmt.Sprintf("a completed probe reported success, but the external echo does not name %s: "+
			"the reachable address cannot be identified", addrs.globalSummary()),
	}
}

// addressFacts is the classification of the collected addresses.
type addressFacts struct {
	globalV4  string
	globalV6  string
	sharedV4  string
	privateV4 string
	// any is true when at least one address parsed, whatever class it fell in.
	any bool
}

func (a addressFacts) summary() string {
	var parts []string
	for _, v := range []string{a.globalV4, a.sharedV4, a.privateV4, a.globalV6} {
		if v != "" {
			parts = append(parts, v)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func (a addressFacts) globalSummary() string {
	var parts []string
	for _, v := range []string{a.globalV6, a.globalV4} {
		if v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, ", ")
}

// classifyAddresses sorts the collected addresses into the classes the verdict
// depends on. An address that does not parse is not an address: it is left out
// rather than guessed at.
func classifyAddresses(in Input) addressFacts {
	var f addressFacts
	for _, raw := range in.WAN4 {
		addr, ok := parseAddr(raw)
		if !ok || !addr.Is4() {
			continue
		}
		f.any = true
		switch {
		case sharedV4.Contains(addr):
			if f.sharedV4 == "" {
				f.sharedV4 = addr.String()
			}
		case isPublicV4(addr):
			if f.globalV4 == "" {
				f.globalV4 = addr.String()
			}
		default:
			if f.privateV4 == "" {
				f.privateV4 = addr.String()
			}
		}
	}
	for _, raw := range in.WAN6 {
		addr, ok := parseAddr(raw)
		if !ok || !addr.Is6() || addr.Is4In6() {
			continue
		}
		f.any = true
		if isGlobalV6(addr) {
			if f.globalV6 == "" {
				f.globalV6 = addr.String()
			}
			continue
		}
		if f.privateV4 == "" && addr.IsPrivate() {
			f.privateV4 = addr.String()
		}
	}
	return f
}

// isPublicV4 reports whether an IPv4 address is one an outside host could
// reach: global unicast, not RFC 1918, not RFC 6598, not link-local, and not
// the reserved ranges Go's netip does NOT cover — RFC 5737 documentation space
// and RFC 2544 benchmark space are global unicast by every stdlib test, so a
// naive predicate would report them as publishable.
func isPublicV4(addr netip.Addr) bool {
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || sharedV4.Contains(addr) {
		return false
	}
	for _, reserved := range []string{"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "198.18.0.0/15"} {
		if netip.MustParsePrefix(reserved).Contains(addr) {
			return false
		}
	}
	return true
}

// documentationV6 is RFC 3849 documentation space: global unicast by address
// type, and never a publishable address.
var documentationV6 = netip.MustParsePrefix("2001:db8::/32")

// isGlobalV6 reports whether an IPv6 address is global-scope. A ULA (fc00::/7)
// is global unicast by address type but is not reachable from outside, which
// is why it is excluded explicitly; so is documentation space.
func isGlobalV6(addr netip.Addr) bool {
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLinkLocalUnicast() &&
		!addr.IsLoopback() && !documentationV6.Contains(addr)
}

// parseAddr accepts a bare address or the CIDR spelling uci stores
// (network.lan.ipaddr is written as 192.168.1.1/24 on a 25.12 install), so the
// classifier does not depend on which spelling the collector happened to read.
func parseAddr(raw string) (netip.Addr, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return netip.Addr{}, false
	}
	if i := strings.IndexByte(value, '/'); i >= 0 {
		value = strings.TrimSpace(value[:i])
	}
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr, true
}

// echoAgrees reports whether the echo names this address in the matching
// family. An absent echo is not agreement.
func echoAgrees(address string, echo *Echo, v6 bool) bool {
	if echo == nil {
		return false
	}
	reported := echo.IPv4
	if v6 {
		reported = echo.IPv6
	}
	addr, ok := parseAddr(reported)
	if !ok {
		return false
	}
	return addr.String() == address
}

// echoContradicts reports whether the echo names a DIFFERENT IPv4 address than
// the one the router believes it has — the signature of carrier-grade NAT.
func echoContradicts(wanV4 string, echo *Echo) bool {
	if echo == nil {
		return false
	}
	reported, ok := parseAddr(echo.IPv4)
	if !ok {
		return false
	}
	return reported.String() != wanV4
}

func probeReason(prefix string, probe *ProbeResult) string {
	if probe == nil || strings.TrimSpace(probe.Reason) == "" {
		return prefix
	}
	return prefix + ": " + strings.TrimSpace(probe.Reason)
}
