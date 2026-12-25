// Package transportmode defines the opt-in transport-mode contract.
//
// failover is the only default mode and works with no MPTCP, FIPS, or mesh
// overlay. Every other mode is an explicit operator choice with capability
// checks and a direct-path fallback. MPTCP is endpoint TCP aggregation, never
// the mesh routing layer; mptcp_fips is the experimental composition where
// FIPS runs above an explicit UDP-over-bond carrier.
package transportmode

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
)

const (
	ModeFailover  = "failover"
	ModeMPTCP     = "mptcp"
	ModeFIPS      = "fips"
	ModeMPTCPFIPS = "mptcp_fips"

	UnderlayRouted          = "routed"
	UnderlayMPTCPUDPCarrier = "mptcp_udp_carrier"

	ScopeControlPeerOnly = "control_peer_only"
	ScopeClientOverlay   = "client_overlay"

	MeshNone   = "none"
	Mesh80211s = "80211s"
)

var modes = []string{ModeFailover, ModeMPTCP, ModeFIPS, ModeMPTCPFIPS}

func ValidModes() []string { return append([]string(nil), modes...) }

// Options are the optional sub-fields that disambiguate the selected mode.
type Options struct {
	FIPSUnderlay string `json:"fips_underlay,omitempty"`
	FIPSScope    string `json:"fips_scope,omitempty"`
	MeshUnderlay string `json:"mesh_underlay,omitempty"`
}

// Normalize fills safe defaults so an old config without these fields behaves
// exactly like the baseline.
func Normalize(mode string, o Options) (string, Options) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		m = ModeFailover
	}
	u := strings.ToLower(strings.TrimSpace(o.FIPSUnderlay))
	if u == "" {
		u = UnderlayRouted
	}
	s := strings.ToLower(strings.TrimSpace(o.FIPSScope))
	if s == "" {
		s = ScopeControlPeerOnly
	}
	mesh := strings.ToLower(strings.TrimSpace(o.MeshUnderlay))
	if mesh == "" {
		mesh = MeshNone
	}
	return m, Options{FIPSUnderlay: u, FIPSScope: s, MeshUnderlay: mesh}
}

// Validate checks the mode and its sub-options without probing the host.
func Validate(mode string, o Options) error {
	m, opts := Normalize(mode, o)
	switch m {
	case ModeFailover, ModeMPTCP, ModeFIPS, ModeMPTCPFIPS:
	default:
		return fmt.Errorf("transport_mode %q is not one of %s", mode, strings.Join(modes, ", "))
	}
	switch opts.FIPSUnderlay {
	case UnderlayRouted, UnderlayMPTCPUDPCarrier:
	default:
		return fmt.Errorf("fips_underlay %q is not one of %s, %s", opts.FIPSUnderlay, UnderlayRouted, UnderlayMPTCPUDPCarrier)
	}
	switch opts.FIPSScope {
	case ScopeControlPeerOnly, ScopeClientOverlay:
	default:
		return fmt.Errorf("fips_scope %q is not one of %s, %s", opts.FIPSScope, ScopeControlPeerOnly, ScopeClientOverlay)
	}
	switch opts.MeshUnderlay {
	case MeshNone, Mesh80211s:
	default:
		return fmt.Errorf("mesh_underlay %q is not one of %s, %s", opts.MeshUnderlay, MeshNone, Mesh80211s)
	}
	if opts.MeshUnderlay == Mesh80211s && m != ModeFIPS && m != ModeMPTCPFIPS {
		return fmt.Errorf("mesh_underlay=80211s is a lab-only FIPS underlay and requires transport_mode fips or mptcp_fips")
	}
	if m == ModeMPTCPFIPS && opts.FIPSUnderlay != UnderlayMPTCPUDPCarrier {
		return fmt.Errorf("transport_mode=mptcp_fips requires fips_underlay=%s (an explicit UDP-over-bond carrier; standard MPTCP has no UDP mode)", UnderlayMPTCPUDPCarrier)
	}
	if m != ModeMPTCPFIPS && opts.FIPSUnderlay == UnderlayMPTCPUDPCarrier {
		return fmt.Errorf("fips_underlay=%s is only valid with transport_mode=mptcp_fips", UnderlayMPTCPUDPCarrier)
	}
	return nil
}

// Capabilities are host facts used for feasibility checks. They are probed
// read-only; nothing in this package changes router state.
type Capabilities struct {
	MPTCPKernel        bool `json:"mptcp_kernel"`
	MPTCPProxy         bool `json:"mptcp_proxy"`
	FIPSDaemon         bool `json:"fips_daemon"`
	FIPSInterface      bool `json:"fips_interface"`
	UDPOverBondCarrier bool `json:"udp_over_bond_carrier"`
	TUN                bool `json:"tun"`
	DirectPath         bool `json:"direct_path"`
}

// Plan is the operator-visible result of selecting a mode: which layers are
// requested, which capabilities are missing, and the safe fallback.
type Plan struct {
	Mode            string       `json:"mode"`
	RequestedMode   string       `json:"requested_mode"`
	Options         Options      `json:"options"`
	Layers          []string     `json:"layers"`
	ApplyMPTCP      bool         `json:"apply_mptcp"`
	ApplyFIPS       bool         `json:"apply_fips"`
	ApplyUDPCarrier bool         `json:"apply_udp_carrier"`
	MeshUnderlay    string       `json:"mesh_underlay"`
	FallbackMode    string       `json:"fallback_mode"`
	Feasible        bool         `json:"feasible"`
	Warnings        []string     `json:"warnings,omitempty"`
	Reason          string       `json:"reason,omitempty"`
	Capabilities    Capabilities `json:"capabilities"`
}

// PlanFor evaluates a requested mode against host capabilities. A missing
// optional capability falls back to failover; it never turns failover into an
// error and never implies UDP-over-bond is enabled by default.
func PlanFor(mode string, o Options, caps Capabilities) (Plan, error) {
	m, opts := Normalize(mode, o)
	if err := Validate(m, opts); err != nil {
		return Plan{RequestedMode: mode, Options: opts, Feasible: false, FallbackMode: ModeFailover, Reason: err.Error(), Capabilities: caps}, err
	}
	plan := Plan{
		Mode:          m,
		RequestedMode: mode,
		Options:       opts,
		FallbackMode:  ModeFailover,
		MeshUnderlay:  opts.MeshUnderlay,
		Feasible:      true,
		Capabilities:  caps,
	}
	if !caps.DirectPath {
		plan.Warnings = append(plan.Warnings, "no direct-path fallback detected; optional overlays must not become the only path")
	}

	switch m {
	case ModeFailover:
		plan.Mode = ModeFailover
		plan.Layers = []string{"L2 links", "L3 IP with health/metric failover", "TCP/UDP", "TollGate portal"}
		plan.Reason = "lightest baseline; no MPTCP, FIPS, or mesh requirement"
		plan.Warnings = append(plan.Warnings, "failover uses one active path at a time; it does not aggregate bandwidth")

	case ModeMPTCP:
		plan.ApplyMPTCP = true
		plan.Layers = []string{"L2 uplinks", "per-uplink policy tables/fwmarks", "MPTCP TCP subflows", "local TCP proxy", "TollGate portal"}
		if !caps.MPTCPKernel || !caps.MPTCPProxy {
			missing := missingNames(map[string]bool{"kernel MPTCP": caps.MPTCPKernel, "MPTCP bond proxy": caps.MPTCPProxy})
			return fallback(plan, fmt.Errorf("transport_mode=mptcp is not feasible: missing %s", missing)), nil
		}
		plan.Warnings = append(plan.Warnings, "MPTCP is TCP-only; UDP and FIPS are not carried by this mode")

	case ModeFIPS:
		plan.ApplyFIPS = true
		plan.Layers = []string{"L2 links", "IP/failover", "fips0 UDP overlay", "FIPS peers/apps; TollGate portal stays on the local AP bridge"}
		if !caps.FIPSDaemon || !caps.FIPSInterface {
			missing := missingNames(map[string]bool{"FIPS daemon": caps.FIPSDaemon, "fips0 interface": caps.FIPSInterface})
			return fallback(plan, fmt.Errorf("transport_mode=fips is not feasible: missing %s", missing)), nil
		}
		if opts.FIPSScope == ScopeClientOverlay {
			plan.Warnings = append(plan.Warnings, "fips_scope=client_overlay is opt-in; the guest captive portal must not be exposed over FIPS by default")
		} else {
			plan.Warnings = append(plan.Warnings, "FIPS control/peer traffic uses the overlay; guest clients remain on the local portal")
		}

	case ModeMPTCPFIPS:
		plan.ApplyMPTCP = true
		plan.ApplyFIPS = true
		plan.ApplyUDPCarrier = true
		plan.Layers = []string{"L2 uplinks", "per-uplink policy/MPTCP", "UDP-over-bond carrier (single UDP transport)", "fips0 mesh overlay", "FIPS peers/apps"}
		missingMap := map[string]bool{
			"kernel MPTCP":          caps.MPTCPKernel,
			"MPTCP bond proxy":      caps.MPTCPProxy,
			"FIPS daemon":           caps.FIPSDaemon,
			"fips0 interface":       caps.FIPSInterface,
			"UDP-over-bond carrier": caps.UDPOverBondCarrier,
			"TUN support":           caps.TUN,
		}
		if missing := missingNames(missingMap); missing != "" {
			return fallback(plan, fmt.Errorf("transport_mode=mptcp_fips is experimental and not feasible: missing %s", missing)), nil
		}
		plan.Warnings = append(plan.Warnings,
			"experimental composition: FIPS UDP rides an explicit UDP-over-bond carrier; this is not standard MPTCP UDP",
			"keep dedicated fwmarks/tables, safe MTU/PMTU, a direct fallback, and a separate trust/payment policy for FIPS flows",
		)
		if opts.MeshUnderlay == Mesh80211s {
			plan.Warnings = append(plan.Warnings, "802.11s mesh underlay is lab-only; the captive portal stays at the IP edge, never on mesh L2")
		}
	}
	return plan, nil
}

func fallback(plan Plan, err error) Plan {
	plan.Mode = ModeFailover
	plan.Feasible = false
	plan.ApplyMPTCP = false
	plan.ApplyFIPS = false
	plan.ApplyUDPCarrier = false
	plan.FallbackMode = ModeFailover
	plan.Reason = err.Error()
	plan.Layers = []string{"L2 links", "L3 IP with health/metric failover", "TCP/UDP", "TollGate portal"}
	plan.Warnings = append(plan.Warnings, "configured mode not applied; baseline failover remains active")
	return plan
}

func missingNames(m map[string]bool) string {
	var out []string
	for name, ok := range m {
		if !ok {
			out = append(out, name)
		}
	}
	// Stable order for the operator-facing message.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return strings.Join(out, ", ")
}

// SystemCapabilities probes the local host read-only. Tests should pass a
// synthetic Capabilities value instead; this is for the CLI status surface.
func SystemCapabilities() Capabilities {
	caps := Capabilities{DirectPath: true}
	if raw, err := os.ReadFile("/proc/sys/net/mptcp/enabled"); err == nil {
		caps.MPTCPKernel = strings.TrimSpace(string(raw)) == "1"
	}
	if _, err := net.InterfaceByName("fips0"); err == nil {
		caps.FIPSInterface = true
	}
	for _, bin := range []string{"fips", "fipsctl"} {
		if _, err := exec.LookPath(bin); err == nil {
			caps.FIPSDaemon = true
			break
		}
	}
	if _, err := os.Stat("/dev/net/tun"); err == nil {
		caps.TUN = true
	}
	// The carrier/proxy flags are configuration facts, not mere binary
	// presence; the caller overlays them from validated config. Keep both
	// false here so an unconfigured host can never look ready by accident.
	return caps
}
