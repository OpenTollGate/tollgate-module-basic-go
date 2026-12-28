package fips_carrier

import (
	"fmt"
	"net"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// ActivationConfig is the explicit carrier boundary required before a future
// listener may be started. Secrets are validated but never included in status.
type ActivationConfig struct {
	Enabled     bool
	Role        Role
	Interface   string
	BindAddress string
	ListenPort  int
	PeerAddress string
	PeerPort    int
	MTU         int
	PeerID      []byte
	Key         []byte
}

// ActivationStatus is pure, fail-closed evidence. It does not start a listener
// or change FIPS, MPTCP, routing, firewall, or UCI state.
type ActivationStatus struct {
	Requested        bool     `json:"requested"`
	Feasible         bool     `json:"feasible"`
	EffectiveCarrier bool     `json:"effective_carrier"`
	PayloadLimit     int      `json:"payload_limit,omitempty"`
	Reasons          []string `json:"reasons,omitempty"`
}

// ValidateActivationConfig validates only local carrier wiring. Cross-layer
// transport requirements are evaluated by EvaluateActivation.
func ValidateActivationConfig(c ActivationConfig) error {
	if c.Role != RoleClient && c.Role != RoleServer {
		return ErrInvalidRole
	}
	if len(c.PeerID) != peerIDSize {
		return ErrInvalidPeer
	}
	if len(c.Key) < 32 {
		return ErrInvalidKey
	}
	if !validInterfaceName(c.Interface) {
		return fmt.Errorf("fips_carrier: explicit bounded interface name is required")
	}
	bind := net.ParseIP(c.BindAddress)
	if bind == nil || bind.IsUnspecified() || bind.IsMulticast() {
		return fmt.Errorf("fips_carrier: explicit non-wildcard bind address is required")
	}
	peer := net.ParseIP(c.PeerAddress)
	if peer == nil || peer.IsUnspecified() || peer.IsMulticast() {
		return fmt.Errorf("fips_carrier: explicit peer address is required")
	}
	if c.ListenPort < 1 || c.ListenPort > 65535 {
		return fmt.Errorf("fips_carrier: listen port must be 1..65535")
	}
	if c.PeerPort < 1 || c.PeerPort > 65535 {
		return fmt.Errorf("fips_carrier: peer port must be 1..65535")
	}
	if c.MTU < 1280 || c.MTU > 1500 {
		return fmt.Errorf("fips_carrier: MTU must be 1280..1500")
	}
	return nil
}

// PayloadLimit returns the largest caller payload that fits the configured
// IPv4/IPv6 minimum-MTU-safe frame budget.
func PayloadLimit(mtu int) int {
	if mtu < 1280 {
		return 0
	}
	limit := mtu - 48 - headerSize - tagSize
	if limit > MaxPayloadSize {
		return MaxPayloadSize
	}
	if limit < 1 {
		return 0
	}
	return limit
}

// EvaluateActivation is a pure capability gate for the explicit UDP-over-bond
// carrier. Every prerequisite must be individually present; absence leaves the
// safe failover outcome and never claims carrier activation.
func EvaluateActivation(cfg config_manager.Config, carrier ActivationConfig, caps config_manager.TransportCapabilities) ActivationStatus {
	status := ActivationStatus{Requested: carrier.Enabled}
	missing := make([]string, 0, 8)
	require := func(ok bool, reason string) {
		if !ok {
			missing = append(missing, reason)
		}
	}

	require(cfg.TransportMode == config_manager.TransportModeMPTCPFIPS, "transport_mode=mptcp_fips is required")
	require(cfg.FIPSUnderlay == config_manager.FIPSUnderlayUDPOverBond, "fips_underlay=udp_over_bond is required")
	require(cfg.FIPSScope == config_manager.FIPSScopeOverlay, "FIPS overlay scope is not enabled")
	require(carrier.Enabled, "UDP-over-bond carrier is not explicitly enabled")
	if carrier.Enabled {
		if err := ValidateActivationConfig(carrier); err != nil {
			missing = append(missing, err.Error())
		} else {
			status.PayloadLimit = PayloadLimit(carrier.MTU)
		}
	} else {
		status.PayloadLimit = 0
	}
	require(caps.MPTCPReady, "kernel MPTCP and a configured bond endpoint are unavailable")
	require(caps.CarrierReady, "MPTCP carrier path is unavailable")
	require(caps.FIPSServiceReady, "FIPS service is unavailable")
	require(caps.FIPSInterfaceUp, "fips0 is unavailable")
	require(caps.DirectPathReady, "direct FIPS fallback path is unavailable")

	if len(missing) != 0 {
		status.Reasons = missing
		status.PayloadLimit = 0
		return status
	}
	status.Feasible = true
	status.EffectiveCarrier = true
	return status
}
