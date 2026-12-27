package config_manager

import "fmt"

const (
	TransportModeFailover  = "failover"
	TransportModeMPTCP     = "mptcp"
	TransportModeFIPS      = "fips"
	TransportModeMPTCPFIPS = "mptcp_fips"

	FIPSUnderlayDirect      = "direct"
	FIPSUnderlayUDPOverBond = "udp_over_bond"
	FIPSScopeDisabled       = "disabled"
	FIPSScopeOverlay        = "overlay"
	MeshUnderlayNone        = "none"
	MeshUnderlay80211s      = "80211s"
)

// TransportCapabilities is an observation of the local device, not operator
// configuration. Runtime appliers populate it from capability probes; this
// configuration-foundation package deliberately performs no network mutation.
type TransportCapabilities struct {
	MPTCPReady       bool `json:"mptcp_ready"`
	FIPSServiceReady bool `json:"fips_service_ready"`
	FIPSInterfaceUp  bool `json:"fips_interface_up"`
	DirectPathReady  bool `json:"direct_path_ready"`
	CarrierReady     bool `json:"carrier_ready"`
	MeshReady        bool `json:"mesh_ready"`
}

// TransportStatus makes the desired/effective distinction explicit. Desired
// values are persisted operator intent. EffectiveMode is computed only and
// must never be written back as though it were an operator decision.
type TransportStatus struct {
	DesiredMode   string   `json:"desired_mode"`
	EffectiveMode string   `json:"effective_mode"`
	Feasible      bool     `json:"feasible"`
	Reasons       []string `json:"reasons,omitempty"`
}

// ValidateTransportIntent only checks relationships expressible without a
// hardware probe. It does not activate anything. Capability failures are
// represented by TransportStatus, which keeps the safe failover fallback
// visible instead of claiming an unavailable layer is active.
func ValidateTransportIntent(c Config) error {
	switch c.TransportMode {
	case TransportModeFailover, TransportModeMPTCP, TransportModeFIPS, TransportModeMPTCPFIPS:
	default:
		return fmt.Errorf("unsupported transport_mode %q", c.TransportMode)
	}
	switch c.FIPSUnderlay {
	case FIPSUnderlayDirect, FIPSUnderlayUDPOverBond:
	default:
		return fmt.Errorf("unsupported fips_underlay %q", c.FIPSUnderlay)
	}
	switch c.FIPSScope {
	case FIPSScopeDisabled, FIPSScopeOverlay:
	default:
		return fmt.Errorf("unsupported fips_scope %q", c.FIPSScope)
	}
	switch c.MeshUnderlay {
	case MeshUnderlayNone, MeshUnderlay80211s:
	default:
		return fmt.Errorf("unsupported mesh_underlay %q", c.MeshUnderlay)
	}
	if c.FIPSUnderlay == FIPSUnderlayUDPOverBond && c.TransportMode != TransportModeMPTCPFIPS {
		return fmt.Errorf("fips_underlay=udp_over_bond requires transport_mode=mptcp_fips")
	}
	if c.MeshUnderlay == MeshUnderlay80211s && c.TransportMode != TransportModeFIPS && c.TransportMode != TransportModeMPTCPFIPS {
		return fmt.Errorf("mesh_underlay=80211s requires a FIPS transport mode")
	}
	return nil
}

// ComputeTransportStatus is pure and fail-closed. It never changes Config or
// system state; callers can safely render it in CLI, CVM, or an admin UI.
func ComputeTransportStatus(c Config, cap TransportCapabilities) TransportStatus {
	status := TransportStatus{DesiredMode: c.TransportMode, EffectiveMode: TransportModeFailover}
	if err := ValidateTransportIntent(c); err != nil {
		status.Reasons = []string{err.Error()}
		return status
	}

	missing := make([]string, 0, 4)
	require := func(ok bool, reason string) {
		if !ok {
			missing = append(missing, reason)
		}
	}
	switch c.TransportMode {
	case TransportModeFailover:
		status.Feasible = true
		return status
	case TransportModeMPTCP:
		require(cap.MPTCPReady, "kernel MPTCP and a configured bond endpoint are unavailable")
	case TransportModeFIPS:
		require(c.FIPSScope == FIPSScopeOverlay, "FIPS overlay scope is not enabled")
		require(c.FIPSUnderlay == FIPSUnderlayDirect, "FIPS direct-IP underlay is not selected")
		require(cap.FIPSServiceReady, "FIPS service is unavailable")
		require(cap.FIPSInterfaceUp, "fips0 is unavailable")
		require(cap.DirectPathReady, "direct FIPS fallback path is unavailable")
	case TransportModeMPTCPFIPS:
		require(c.FIPSScope == FIPSScopeOverlay, "FIPS overlay scope is not enabled")
		require(c.FIPSUnderlay == FIPSUnderlayUDPOverBond, "UDP-over-bond carrier is not selected")
		require(cap.MPTCPReady, "kernel MPTCP and a configured bond endpoint are unavailable")
		require(cap.FIPSServiceReady, "FIPS service is unavailable")
		require(cap.FIPSInterfaceUp, "fips0 is unavailable")
		require(cap.CarrierReady, "UDP-over-bond carrier is unavailable")
		require(cap.DirectPathReady, "direct FIPS fallback path is unavailable")
	}
	if c.MeshUnderlay == MeshUnderlay80211s {
		require(cap.MeshReady, "80211s mesh underlay is unavailable")
	}
	if len(missing) != 0 {
		status.Reasons = missing
		return status
	}
	status.Feasible = true
	status.EffectiveMode = c.TransportMode
	return status
}
