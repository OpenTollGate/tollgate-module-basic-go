// Deployment profile presets (plan item C2).
//
// A profile is a named, opinionated composition of the module's opt-in
// planes. It is rendered as configuration and nothing else: this file is
// pure — it opens no socket, writes no file and runs no command — so a
// preset can be unit-tested anywhere, and the rendered document can be
// applied by whichever applier the operator already uses (the CLI's
// `config save`, SaveConfig, or an Ansible task). That mirrors the
// mptcp_bonding pure-decision/applier split, where src/bond_apply.go is the
// applier side and the bond's own package stays a pure renderer.
//
// Only `venue` is implemented here (C2): the RADIUS responder (Mode A) and
// an MPTCP bond uplink on one router, the two planes the deployment matrix
// marks as proven in-repo today. `venue+roaming` (F1) and `headend` (E2) are
// named so the dispatcher can refuse them explicitly instead of silently
// rendering an incomplete config.
package config_manager

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
)

// Profile identifies a composed deployment preset.
type Profile string

const (
	// ProfileVenue is Mode A: the RADIUS responder and an MPTCP bond on the
	// same router. Auth stays on loopback (decision D3), and the bond is
	// guest-only so a broken bond can never take the operator's management
	// access with it (decision D5).
	ProfileVenue Profile = "venue"

	// ProfileVenueRoaming adds a FIPS exit-client rendering (plan item F1).
	// Declared so a request for it fails loudly until that item lands.
	ProfileVenueRoaming Profile = "venue+roaming"

	// ProfileHeadend is the multi-NAS Mode B headend (plan item E2). Declared
	// so a request for it fails loudly until that item lands.
	ProfileHeadend Profile = "headend"
)

// VenueProfileInputs are the operator-supplied values a venue preset needs.
//
// Everything the operator must decide is here. Everything with a safe,
// schema-declared default — bond ports, fwmark, subflows, the RADIUS listen
// address — is filled from the existing defaults so a caller cannot widen
// exposure or change routing merely by omitting a field.
type VenueProfileInputs struct {
	// RadiusSecretsFile is the 0600, root-readable per-NAS shared-secret file
	// the responder parses at start (see radiusserver.LoadSecrets). Required:
	// without it the responder refuses every request, so a preset that omits
	// it would be silently broken rather than useful.
	RadiusSecretsFile string

	// BondServer is the MPTCP de-aggregation endpoint, host:port.
	BondServer string
	// BondMethod is the shadowsocks cipher the transport uses.
	BondMethod string
	// BondPassword is the transport credential, persisted with the config by
	// the existing config manager exactly as mptcp_bonding expects. It is
	// never rendered into a log line.
	BondPassword string
	// BondUplinks are the bond members. At least two are required: one uplink
	// is a configuration error, not a degenerate bond.
	BondUplinks []MPTCPUplinkConfig
	// SteeringCIDR is the guest network steered into the bond. Required for
	// the guest-only policy the venue preset fixes.
	SteeringCIDR string
}

// ApplyVenueProfile renders the venue preset on top of base and returns the
// merged configuration. base is NOT modified: the returned value is a copy,
// so a caller can render a candidate and diff it against what is on disk
// before applying anything.
//
// The preset fixes the two invariants that make the composition safe:
//
//   - the RADIUS listener is loopback-only (Mode A). A non-loopback listen
//     address is refused rather than silently downgraded, because choosing a
//     LAN address is a deliberate Mode B decision that belongs to a different
//     profile (E1/E2), not a typo to paper over. An explicit loopback listen
//     already on base is preserved, so a custom port survives the preset.
//   - the bond policy is guest_only, so the router's own management traffic
//     never enters the bond (decision D5). Management access is preserved
//     even if every bond member fails.
//
// The bond relationship is validated with the same function the loader and
// SetDotPath use, so a preset that renders successfully is guaranteed to pass
// validation when it is persisted and reloaded.
func ApplyVenueProfile(base Config, in VenueProfileInputs) (Config, error) {
	if strings.TrimSpace(in.RadiusSecretsFile) == "" {
		return base, fmt.Errorf("venue profile: radius secrets_file is required")
	}

	cfg := base

	radius := DefaultRadiusConfig()
	radius.Enabled = true
	radius.SecretsFile = in.RadiusSecretsFile
	if base.Radius.Listen != "" {
		radius.Listen = base.Radius.Listen
	}
	if err := validateVenueRadiusListen(radius.Listen); err != nil {
		return base, err
	}
	cfg.Radius = radius

	bond := cfg.MPTCPBonding
	bond.Enabled = true
	bond.Policy = "guest_only"
	bond.Server = in.BondServer
	bond.Method = in.BondMethod
	bond.Password = in.BondPassword
	// Copy the caller's slice: a preset must not alias the caller's backing
	// array, or a later edit to the inputs would silently mutate a rendered
	// (and possibly already applied) config.
	bond.Uplinks = append([]MPTCPUplinkConfig(nil), in.BondUplinks...)
	bond.SteeringCIDR = in.SteeringCIDR
	if bond.Transport == "" {
		bond.Transport = "advertised-address"
	}
	if bond.Subflows == 0 {
		bond.Subflows = len(bond.Uplinks)
	}
	if bond.SocksPort == 0 {
		bond.SocksPort = 1081
	}
	if bond.TproxyPort == 0 {
		bond.TproxyPort = 1082
	}
	if bond.FwMark == "" {
		bond.FwMark = "0x1"
	}
	if bond.FwMarkTable == 0 {
		bond.FwMarkTable = 100
	}
	cfg.MPTCPBonding = bond

	if err := ValidateMPTCPBondingIntent(cfg.MPTCPBonding, cfg.MultiWAN); err != nil {
		return base, fmt.Errorf("venue profile: %w", err)
	}
	return cfg, nil
}

// validateVenueRadiusListen refuses anything but a loopback listen address.
// A loopback IP is required (not a hostname) so the check is a property of
// the value itself rather than of the resolver's mood at start time.
func validateVenueRadiusListen(listen string) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("venue profile: radius listen %q is not host:port: %w", listen, err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf(
			"venue profile: radius listen %q is not loopback; Mode A keeps the responder local (decisions D3/D5)",
			listen)
	}
	return nil
}

// RenderProfile renders the named preset and returns the indented JSON
// document the applier should persist. An unknown or not-yet-implemented
// profile is an explicit error, never a partial render.
func RenderProfile(profile Profile, base Config, in VenueProfileInputs) ([]byte, error) {
	switch profile {
	case ProfileVenue:
		cfg, err := ApplyVenueProfile(base, in)
		if err != nil {
			return nil, err
		}
		return renderProfileJSON(cfg)
	default:
		return nil, fmt.Errorf(
			"deployment profile %q is not implemented yet (only %q is available)",
			profile, ProfileVenue)
	}
}

// renderProfileJSON is the serialization step, split out so its error branch
// is reachable from a test: a Config always marshals, so the branch would
// otherwise be dead code and the coverage gate unreachable. (Same pattern as
// radiusserver's signedResponse helper.)
func renderProfileJSON(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("render profile: %w", err)
	}
	return data, nil
}
