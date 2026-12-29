package config_manager

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// This file declares the operator's PUBLISH INTENT and nothing else.
//
// The module does not publish. It never writes a `ddns-scripts` uci section,
// never writes a `config redirect` section, never installs an nft rule, never
// opens a listener and is not an ACME client. Those are the siblings' jobs
// (conwrt's `ddns` use case and `port_forward.py`; OpenTollGate/tollgate-ingress
// for the provider/DNS/certificate path and the external probe) — one writer per
// uci section. What this file adds is the declared choice, a pure plan object a
// sibling can consume, and the refusal rails that stop an unsafe intent from
// ever being emitted. See docs/architecture/public-ingress-decision.md.

// The admin_access values, spelled exactly as the config schema's enum. The
// loopback-only value is a hard refusal for ingress: an operator who declared
// that nothing off the router may reach the administration surfaces has already
// said this router does not trust off-router peers.
const (
	AdminAccessPrivate  = "br-private"
	AdminAccessMgmt     = "br-mgmt"
	AdminAccessBoth     = "both"
	AdminAccessLoopback = "loopback-only"
)

// The provider values. They are the five ddns-scripts service names the conwrt
// `ddns` use case already maps (scripts/use_cases/ddns.py) plus `custom`. An
// intent naming anything else would be a declaration the renderer cannot apply.
const (
	IngressProviderCloudflare = "cloudflare"
	IngressProviderDuckDNS    = "duckdns"
	IngressProviderNoIP       = "noip"
	IngressProviderDynu       = "dynu"
	IngressProviderDeSEC      = "desec"
	IngressProviderCustom     = "custom"
)

const (
	IngressIPVersionIPv4 = "ipv4"
	IngressIPVersionIPv6 = "ipv6"
	IngressIPVersionBoth = "both"
)

const (
	IngressProtocolTCP = "tcp"
	IngressProtocolUDP = "udp"
)

// The TLS modes the intent may declare. `request` means the operator WANTS a
// certificate; issuing it is the sibling's job, not this module's — this module
// is not an ACME client and has no certificate path at all.
const (
	IngressTLSNone             = "none"
	IngressTLSOperatorSupplied = "operator_supplied"
	IngressTLSRequest          = "request"
)

// IngressIntentVersion is the schema version of the emitted plan object. A
// sibling that consumes the plan pins this, so a field's meaning cannot change
// under it silently.
const IngressIntentVersion = 1

// IngressRecheckNotice travels INSIDE every emitted intent, so a renderer that
// stores or hand-edits the plan still carries the rule with it.
//
// The reason is not politeness: every rail in this file is evaluated against
// the state read at EMIT time. A sibling that applies the plan later can be
// handed a target that has moved (the internal service rebound to another
// port), a hostname that was re-pointed, or a hand-edited intent that never
// went through CheckIngressRails at all. A rail enforced only at emit time is
// therefore advisory, and the renderer must re-check at apply time.
const IngressRecheckNotice = "re-check every rail against live state at apply time: this plan was validated when it was emitted, and the internal target, the hostname and this document itself may all have changed since"

// IngressConfig is the declared publish intent. It is DISABLED by default and
// deliberately NOT omitempty: defaults_parity_test.go skips a whole subtree
// whose key is absent from the shipped JSON, so an omitted section would have
// its declared defaults unchecked — the exact drift that test exists to catch.
type IngressConfig struct {
	Enabled bool                 `json:"enabled"`
	Service IngressServiceConfig `json:"service"`
}

// IngressServiceConfig is the one service this router declares it wants to
// publish. It carries NO credential: the operator's ddns password/token stays
// in the renderer's own protected storage, never in the intent.
type IngressServiceConfig struct {
	Hostname string `json:"hostname"`
	Provider string `json:"provider"`
	// UpdateURL is the provider update URL, used only when Provider is
	// `custom`. It is a URL, not a credential.
	UpdateURL string `json:"update_url"`
	// WANInterface names the uplink whose address the hostname should follow.
	// Empty means "the interface this router actually uses", decided by the
	// renderer, not guessed here.
	WANInterface string `json:"wan_interface"`
	IPVersion    string `json:"ip_version"`
	Protocol     string `json:"protocol"`
	// ExternalPort is the port the outside connects to.
	ExternalPort int `json:"external_port"`
	// InternalAddress is the LAN service this port forwards to. It may be a
	// name: the rails are checked on what it RESOLVES to, never on this string.
	InternalAddress string `json:"internal_address"`
	InternalPort    int    `json:"internal_port"`
	TLS             string `json:"tls"`
}

// IngressTarget is the RESOLVED internal target. Resolved is what separates a
// checked target from an unchecked string: an address that did not resolve must
// never be treated as a target.
type IngressTarget struct {
	Address  string `json:"address"`
	Port     int    `json:"port"`
	Resolved bool   `json:"resolved"`
}

// IngressBoundListener is one listener the router already answers on, as read
// from live state. The rail is expressed over this rather than over the port
// table so it survives a moved entry pair: whoever is bound on the port owns it.
type IngressBoundListener struct {
	Owner string `json:"owner"`
	Port  int    `json:"port"`
}

// IngressRailsInput is everything CheckIngressRails is allowed to look at.
type IngressRailsInput struct {
	Intent IngressConfig
	Target IngressTarget
	// Bound is the set of listeners the router answers on right now (admin
	// board, LuCI, the discovery API), read from live state.
	Bound []IngressBoundListener
	// AdminAccess is the config's admin_access value, verbatim.
	AdminAccess string
}

// IngressIntent is the emitted plan object: what the operator declared, against
// the target that was actually resolved, with the apply-time re-check notice
// attached.
type IngressIntent struct {
	Version         int           `json:"version"`
	Hostname        string        `json:"hostname"`
	Provider        string        `json:"provider"`
	UpdateURL       string        `json:"update_url,omitempty"`
	WANInterface    string        `json:"wan_interface,omitempty"`
	IPVersion       string        `json:"ip_version"`
	Protocol        string        `json:"protocol"`
	ExternalPort    int           `json:"external_port"`
	InternalAddress string        `json:"internal_address"`
	InternalPort    int           `json:"internal_port"`
	TLS             string        `json:"tls"`
	Target          IngressTarget `json:"target"`
	// Recheck is IngressRecheckNotice. It is a field of the emitted document,
	// not a comment about it.
	Recheck string `json:"recheck"`
}

// IngressProviders returns the provider enum in a stable order. It is the
// single declaration the schema enum, the validation and the tests all read.
func IngressProviders() []string {
	return []string{
		IngressProviderCloudflare,
		IngressProviderDuckDNS,
		IngressProviderNoIP,
		IngressProviderDynu,
		IngressProviderDeSEC,
		IngressProviderCustom,
	}
}

// ingressReservedPorts are the ports this router's own surfaces answer on. They
// are refusals, not defaults to be configured around: publishing any of them
// puts a control surface on the WAN.
var ingressReservedPorts = map[int]string{
	2121: "the TollGate discovery API",
	8090: "the admin board",
	8443: "the admin board",
	8080: "LuCI's entry pair",
	443:  "LuCI's entry pair",
}

// IngressReservedPortReason answers whether a port is one of the router's own
// control surfaces, and names it.
func IngressReservedPortReason(port int) (string, bool) {
	reason, ok := ingressReservedPorts[port]
	return reason, ok
}

// ingressHostnameRe bounds a hostname to something a DNS provider could
// actually hold. It is a shape gate, not a resolution: whether the name points
// here is a different question, answered by the external probe.
var ingressHostnameRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$`)

// ValidateIngressIntent checks the declaration's own coherence. A DISABLED
// section declares nothing and is always legal — that is what makes the section
// safe to ship on every router. An ENABLED one must be complete, because an
// incomplete intent is one a sibling cannot apply.
//
// This is deliberately NOT wired into ValidateNetworkIntent: nothing acts on
// the section at boot, so a half-written enabled section must be refused at
// plan time with a precise reason rather than block the router from starting.
func ValidateIngressIntent(c IngressConfig) error {
	if !c.Enabled {
		return nil
	}
	s := c.Service
	if strings.TrimSpace(s.Hostname) == "" {
		return fmt.Errorf("ingress.service.hostname is required when ingress.enabled is true")
	}
	if !ingressHostnameRe.MatchString(strings.TrimSpace(s.Hostname)) {
		return fmt.Errorf("ingress.service.hostname %q is not a hostname", s.Hostname)
	}
	if !isIngressProvider(s.Provider) {
		return fmt.Errorf("ingress.service.provider %q is not one of %v", s.Provider, IngressProviders())
	}
	if s.Provider == IngressProviderCustom {
		if strings.TrimSpace(s.UpdateURL) == "" {
			return fmt.Errorf("ingress.service.update_url is required when provider is %q", IngressProviderCustom)
		}
		if !strings.HasPrefix(strings.TrimSpace(s.UpdateURL), "https://") {
			return fmt.Errorf("ingress.service.update_url must be an https URL, got %q", s.UpdateURL)
		}
	}
	if !isIngressIPVersion(s.IPVersion) {
		return fmt.Errorf("ingress.service.ip_version %q is not one of %s, %s, %s",
			s.IPVersion, IngressIPVersionIPv4, IngressIPVersionIPv6, IngressIPVersionBoth)
	}
	if !isIngressProtocol(s.Protocol) {
		return fmt.Errorf("ingress.service.protocol %q is not one of %s, %s",
			s.Protocol, IngressProtocolTCP, IngressProtocolUDP)
	}
	if s.ExternalPort < 1 || s.ExternalPort > 65535 {
		return fmt.Errorf("ingress.service.external_port must be between 1 and 65535, got %d", s.ExternalPort)
	}
	if strings.TrimSpace(s.InternalAddress) == "" {
		return fmt.Errorf("ingress.service.internal_address is required when ingress.enabled is true")
	}
	if s.InternalPort < 1 || s.InternalPort > 65535 {
		return fmt.Errorf("ingress.service.internal_port must be between 1 and 65535, got %d", s.InternalPort)
	}
	if !isIngressTLS(s.TLS) {
		return fmt.Errorf("ingress.service.tls %q is not one of %s, %s, %s",
			s.TLS, IngressTLSNone, IngressTLSOperatorSupplied, IngressTLSRequest)
	}
	return nil
}

// CheckIngressRails refuses an intent a sibling could apply unsafely. It
// returns a refusal with a precise reason rather than a partial plan, and it
// returns nil ONLY for an intent that is safe to emit.
//
// The order is deliberate. A live listener conflict is checked first because it
// names the owner, which is more actionable than a static port table; the
// static table is the fallback for a router that has not (yet) bound anything.
func CheckIngressRails(in IngressRailsInput) error {
	if !in.Intent.Enabled {
		return fmt.Errorf("ingress.enabled is false: this router has not declared a service to publish")
	}
	if err := ValidateIngressIntent(in.Intent); err != nil {
		return err
	}
	if in.AdminAccess == AdminAccessLoopback {
		return fmt.Errorf("admin_access is %q: this router's administration surfaces answer nothing off the router, "+
			"so a published service cannot be operated — clear admin_access first", AdminAccessLoopback)
	}
	if !in.Target.Resolved {
		return fmt.Errorf("cannot resolve the internal target %q to an address: the rails are checked against what the "+
			"service actually resolves to, and an unresolved target is not a target", in.Intent.Service.InternalAddress)
	}
	addr, ok := parseIngressAddr(in.Target.Address)
	if !ok {
		return fmt.Errorf("the resolved internal target %q is not an address", in.Target.Address)
	}
	if addr.IsLoopback() {
		return fmt.Errorf("the resolved internal target %s is a loopback address: publishing a router-local service "+
			"to the WAN is not a service", addr)
	}

	// A listener the router already answers on is never shared with a published
	// service, whatever port table says. Checked before the static table so the
	// refusal names the owner.
	for _, listener := range in.Bound {
		if listener.Port == in.Intent.Service.ExternalPort {
			return fmt.Errorf("the external_port %d is already answered by %s: the published service must not share a "+
				"listener with the router's own surfaces", listener.Port, listener.Owner)
		}
		if listener.Port == in.Target.Port {
			return fmt.Errorf("the resolved internal target port %d is already answered by %s: the published service "+
				"must not share a listener with the router's own surfaces", listener.Port, listener.Owner)
		}
	}

	if reason, reserved := IngressReservedPortReason(in.Intent.Service.ExternalPort); reserved {
		return fmt.Errorf("external_port %d is %s: it must never be published on a WAN interface",
			in.Intent.Service.ExternalPort, reason)
	}
	if reason, reserved := IngressReservedPortReason(in.Target.Port); reserved {
		return fmt.Errorf("the resolved target port %d is %s: it must never be published on a WAN interface",
			in.Target.Port, reason)
	}
	return nil
}

// BuildIngressIntent emits the plan object for a safe declaration. It validates
// first: a caller that skipped CheckIngressRails still cannot get an intent out
// of an unsafe declaration.
func BuildIngressIntent(c IngressConfig, target IngressTarget) (IngressIntent, error) {
	if err := ValidateIngressIntent(c); err != nil {
		return IngressIntent{}, err
	}
	if !c.Enabled {
		return IngressIntent{}, fmt.Errorf("ingress.enabled is false: there is no intent to emit")
	}
	if !target.Resolved {
		return IngressIntent{}, fmt.Errorf("the internal target is not resolved: refusing to emit an intent a sibling could apply")
	}
	return IngressIntent{
		Version:         IngressIntentVersion,
		Hostname:        c.Service.Hostname,
		Provider:        c.Service.Provider,
		UpdateURL:       c.Service.UpdateURL,
		WANInterface:    c.Service.WANInterface,
		IPVersion:       c.Service.IPVersion,
		Protocol:        c.Service.Protocol,
		ExternalPort:    c.Service.ExternalPort,
		InternalAddress: c.Service.InternalAddress,
		InternalPort:    c.Service.InternalPort,
		TLS:             c.Service.TLS,
		Target:          target,
		Recheck:         IngressRecheckNotice,
	}, nil
}

// MarshalIngressIntent renders the plan as the one JSON object a sibling reads.
func MarshalIngressIntent(intent IngressIntent) ([]byte, error) {
	return json.MarshalIndent(intent, "", "  ")
}

func isIngressProvider(v string) bool {
	for _, p := range IngressProviders() {
		if p == v {
			return true
		}
	}
	return false
}

func isIngressIPVersion(v string) bool {
	switch v {
	case IngressIPVersionIPv4, IngressIPVersionIPv6, IngressIPVersionBoth:
		return true
	}
	return false
}

func isIngressProtocol(v string) bool {
	return v == IngressProtocolTCP || v == IngressProtocolUDP
}

func isIngressTLS(v string) bool {
	switch v {
	case IngressTLSNone, IngressTLSOperatorSupplied, IngressTLSRequest:
		return true
	}
	return false
}

// parseIngressAddr accepts a bare address or the CIDR spelling uci stores, the
// same leniency the reachability classifier uses.
func parseIngressAddr(raw string) (netip.Addr, bool) {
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
