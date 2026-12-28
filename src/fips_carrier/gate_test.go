package fips_carrier

import (
	"bytes"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func activationConfig() ActivationConfig {
	return ActivationConfig{
		Enabled:     true,
		Role:        RoleClient,
		Interface:   "wan-a",
		BindAddress: "192.0.2.10",
		ListenPort:  41000,
		PeerAddress: "198.51.100.20",
		PeerPort:    41000,
		MTU:         1280,
		PeerID:      bytes.Repeat([]byte{7}, peerIDSize),
		Key:         bytes.Repeat([]byte{9}, 32),
	}
}

func activationTransport() config_manager.Config {
	return config_manager.Config{
		TransportMode: config_manager.TransportModeMPTCPFIPS,
		FIPSUnderlay:  config_manager.FIPSUnderlayUDPOverBond,
		FIPSScope:     config_manager.FIPSScopeOverlay,
	}
}

func allCarrierCapabilities() config_manager.TransportCapabilities {
	return config_manager.TransportCapabilities{
		MPTCPReady:       true,
		CarrierReady:     true,
		FIPSServiceReady: true,
		FIPSInterfaceUp:  true,
		DirectPathReady:  true,
	}
}

func TestEvaluateActivationRequiresEveryLayer(t *testing.T) {
	status := EvaluateActivation(activationTransport(), activationConfig(), allCarrierCapabilities())
	if !status.Requested || !status.Feasible || !status.EffectiveCarrier {
		t.Fatalf("complete explicit configuration must be feasible: %#v", status)
	}
	if status.PayloadLimit != MaxPayloadSize {
		t.Fatalf("payload limit = %d, want %d", status.PayloadLimit, MaxPayloadSize)
	}
}

func TestEvaluateActivationFailsClosedForEachMissingCapability(t *testing.T) {
	cases := map[string]func(*config_manager.TransportCapabilities){
		"mptcp":       func(c *config_manager.TransportCapabilities) { c.MPTCPReady = false },
		"carrier":     func(c *config_manager.TransportCapabilities) { c.CarrierReady = false },
		"fips":        func(c *config_manager.TransportCapabilities) { c.FIPSServiceReady = false },
		"fips0":       func(c *config_manager.TransportCapabilities) { c.FIPSInterfaceUp = false },
		"direct path": func(c *config_manager.TransportCapabilities) { c.DirectPathReady = false },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			caps := allCarrierCapabilities()
			mutate(&caps)
			status := EvaluateActivation(activationTransport(), activationConfig(), caps)
			if status.Feasible || status.EffectiveCarrier || len(status.Reasons) == 0 {
				t.Fatalf("missing %s must fail closed: %#v", name, status)
			}
			if status.PayloadLimit != 0 {
				t.Fatalf("infeasible activation must not advertise a payload limit: %#v", status)
			}
		})
	}
}

func TestEvaluateActivationRejectsWrongTransportComposition(t *testing.T) {
	cases := map[string]func(*config_manager.Config){
		"mode":     func(c *config_manager.Config) { c.TransportMode = config_manager.TransportModeFIPS },
		"underlay": func(c *config_manager.Config) { c.FIPSUnderlay = config_manager.FIPSUnderlayDirect },
		"scope":    func(c *config_manager.Config) { c.FIPSScope = config_manager.FIPSScopeDisabled },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := activationTransport()
			mutate(&cfg)
			status := EvaluateActivation(cfg, activationConfig(), allCarrierCapabilities())
			if status.Feasible || status.EffectiveCarrier || len(status.Reasons) == 0 {
				t.Fatalf("wrong %s must fail closed: %#v", name, status)
			}
		})
	}
}

func TestEvaluateActivationRequiresExplicitCarrierEnable(t *testing.T) {
	carrier := activationConfig()
	carrier.Enabled = false
	status := EvaluateActivation(activationTransport(), carrier, allCarrierCapabilities())
	if status.Requested || status.Feasible || status.EffectiveCarrier || status.PayloadLimit != 0 {
		t.Fatalf("disabled carrier must remain inert: %#v", status)
	}
	if len(status.Reasons) == 0 || !strings.Contains(strings.Join(status.Reasons, " "), "not explicitly enabled") {
		t.Fatalf("disabled carrier must explain refusal: %#v", status)
	}
}

func TestValidateActivationConfigRejectsIncompleteBoundary(t *testing.T) {
	cases := map[string]func(*ActivationConfig){
		"role":          func(c *ActivationConfig) { c.Role = "" },
		"interface":     func(c *ActivationConfig) { c.Interface = "bad interface" },
		"peer id":       func(c *ActivationConfig) { c.PeerID = c.PeerID[:15] },
		"key":           func(c *ActivationConfig) { c.Key = c.Key[:31] },
		"wildcard bind": func(c *ActivationConfig) { c.BindAddress = "0.0.0.0" },
		"peer address":  func(c *ActivationConfig) { c.PeerAddress = "::" },
		"listen port":   func(c *ActivationConfig) { c.ListenPort = 0 },
		"peer port":     func(c *ActivationConfig) { c.PeerPort = 70000 },
		"small mtu":     func(c *ActivationConfig) { c.MTU = 1279 },
		"large mtu":     func(c *ActivationConfig) { c.MTU = 1501 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := activationConfig()
			mutate(&cfg)
			status := EvaluateActivation(activationTransport(), cfg, allCarrierCapabilities())
			if status.Feasible || status.EffectiveCarrier || len(status.Reasons) == 0 {
				t.Fatalf("invalid %s must fail closed: %#v", name, status)
			}
		})
	}
}

func TestEvaluateActivationDoesNotExposeKeyMaterial(t *testing.T) {
	carrier := activationConfig()
	carrier.Key = bytes.Repeat([]byte("s3cr3t-fixture-key-"), 2)
	status := EvaluateActivation(activationTransport(), carrier, config_manager.TransportCapabilities{})
	reasons := strings.Join(status.Reasons, " ")
	if strings.Contains(reasons, "s3cr3t") {
		t.Fatalf("status leaked key material: %q", reasons)
	}
}

func TestPayloadLimitNeverExceedsConfiguredMTUBudget(t *testing.T) {
	if got := PayloadLimit(1280); got != 1168 {
		t.Fatalf("PayloadLimit(1280) = %d, want 1168", got)
	}
	if got := PayloadLimit(1500); got != MaxPayloadSize {
		t.Fatalf("PayloadLimit(1500) = %d, want capped %d", got, MaxPayloadSize)
	}
	if got := PayloadLimit(900); got != 0 {
		t.Fatalf("PayloadLimit(900) = %d, want 0", got)
	}
}
