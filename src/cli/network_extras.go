package cli

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/capability_registry"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/stealthssid"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/transportmode"
)

// handleStealthNetworkCommand is the explicit suggestion/apply UX behind the
// CLI and ContextVM. Suggestions are generated offline and never written;
// only `apply <ssid>` writes the operator's explicit choice.
func (s *CLIServer) handleStealthNetworkCommand(args []string) CLIResponse {
	if len(args) == 0 {
		return CLIResponse{Success: false, Error: "stealth command requires an action (status, suggest, apply)", Timestamp: time.Now()}
	}
	cfg := s.configManager.GetConfig()
	switch args[0] {
	case "status":
		mode := stealthssid.ModeBranded
		guest := ""
		if cfg != nil {
			mode = stealthssid.NormalizeMode(cfg.StealthSSIDMode)
			guest = cfg.GuestSSID
		}
		return CLIResponse{
			Success: true,
			Message: "Stealth SSID status (suggestions are never auto-applied)",
			Data: map[string]interface{}{
				"stealth_ssid_mode":       mode,
				"guest_ssid":              guest,
				"guest_ssid_selected":     guest != "",
				"suggestion_only":         true,
				"auto_apply_suggestions":  false,
				"hidden_ssid_is_security": false,
			},
			Timestamp: time.Now(),
		}
	case "suggest":
		count := 5
		if len(args) > 1 {
			if n, err := strconv.Atoi(args[1]); err == nil && n > 0 {
				count = n
			}
		}
		forbidden := []string{}
		if cfg != nil {
			private := strings.TrimSpace(cfg.PrivateSSID)
			if private == "" {
				private, _ = getUCIValue("wireless.private_radio0.ssid")
			}
			// Only the router's own names are forbidden by default. Neighbour
			// scan results are intentionally not read here: the offline
			// generator must not depend on or copy neighbours.
			forbidden = stealthssid.ForbiddenFromState(cfg.GuestSSID, private, nil)
		}
		suggestions, err := stealthssid.GenerateOffline(count, rand.Reader, forbidden)
		if err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		return CLIResponse{
			Success: true,
			Message: fmt.Sprintf("%d offline suggestion(s); nothing was written. Choose one with `network stealth apply <ssid>` or a custom name.", len(suggestions)),
			Data: map[string]interface{}{
				"suggestions": suggestions,
				"source":      "offline",
				"selected":    false,
			},
			Timestamp: time.Now(),
		}
	case "apply":
		if len(args) < 2 {
			return CLIResponse{Success: false, Error: "stealth apply requires an explicit ssid (use `network stealth suggest` for suggestions)", Timestamp: time.Now()}
		}
		ssid := args[1]
		private := ""
		if cfg != nil {
			private = cfg.PrivateSSID
		}
		if private == "" {
			private, _ = getUCIValue("wireless.private_radio0.ssid")
		}
		if err := stealthssid.ValidateGuestSSID(ssid, private); err != nil {
			return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
		}
		return s.handleConfigSet("guest_ssid", ssid)
	default:
		return CLIResponse{Success: false, Error: fmt.Sprintf("Unknown stealth action %q (supported: status, suggest, apply)", args[0]), Timestamp: time.Now()}
	}
}

// handleTransportCommand reports the selected transport composition and its
// feasibility. It is read-only: changing transport_mode is an explicit config
// write, and the plan reports fallback instead of pretending an unavailable
// layer is active.
func (s *CLIServer) handleTransportCommand(args []string) CLIResponse {
	if len(args) > 0 && args[0] != "status" {
		return CLIResponse{Success: false, Error: fmt.Sprintf("Unknown transport action %q (supported: status)", args[0]), Timestamp: time.Now()}
	}
	cfg := s.configManager.GetConfig()
	mode := transportmode.ModeFailover
	opts := transportmode.Options{}
	if cfg != nil {
		mode = cfg.TransportMode
		opts = transportmode.Options{FIPSUnderlay: cfg.FIPSUnderlay, FIPSScope: cfg.FIPSScope, MeshUnderlay: cfg.MeshUnderlay}
		caps := transportmode.SystemCapabilities()
		// Configuration facts overlay the read-only binary/interface probe.
		caps.MPTCPProxy = cfg.MPTCPBonding.Enabled && cfg.MPTCPBonding.SocksPort > 0
		// The experimental carrier is available only when explicitly enabled
		// with a complete client or server endpoint configuration. Even then,
		// mptcp_fips remains opt-in and the plan still refuses missing
		// kernel/FIPS/TUN/direct-fallback capabilities.
		carrierMode := strings.ToLower(strings.TrimSpace(cfg.UDPCarrierMode))
		caps.UDPOverBondCarrier = cfg.UDPCarrierEnabled &&
			((carrierMode == "client" && cfg.UDPCarrierListen != "" && cfg.UDPCarrierServer != "") ||
				(carrierMode == "server" && cfg.UDPCarrierListen != "" && cfg.UDPCarrierTarget != ""))
		plan, _ := transportmode.PlanFor(mode, opts, caps)
		return CLIResponse{Success: true, Message: planMessage(plan), Data: plan, Timestamp: time.Now()}
	}
	plan, _ := transportmode.PlanFor(mode, opts, transportmode.Capabilities{DirectPath: true})
	return CLIResponse{Success: true, Message: planMessage(plan), Data: plan, Timestamp: time.Now()}
}

func planMessage(plan transportmode.Plan) string {
	if plan.Feasible {
		return fmt.Sprintf("transport_mode=%s feasible; fallback=%s", plan.Mode, plan.FallbackMode)
	}
	return fmt.Sprintf("transport requested %q is not feasible: %s; baseline %s remains active", plan.RequestedMode, plan.Reason, plan.FallbackMode)
}

func (s *CLIServer) handleCapabilitiesCommand() CLIResponse {
	tools := capability_registry.ToolSurface()
	return CLIResponse{
		Success: true,
		Message: "Admin capability registry (ContextVM tools; excluded money/secret operations are never tools)",
		Data: map[string]interface{}{
			"tools":         tools,
			"excluded":      capability_registry.Excluded,
			"read_policies": []string{capability_registry.ReadPublic, capability_registry.ReadOwner},
		},
		Timestamp: time.Now(),
	}
}
