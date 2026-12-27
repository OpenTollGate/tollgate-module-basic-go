package config_manager

import (
	"reflect"
	"strings"
	"testing"
)

const plannerCredential = "fixture-value-not-a-secret"

func validPlannerConfig() Config {
	cfg := *NewDefaultConfig()
	cfg.MultiWAN = &MultiWANConfig{
		Enabled: true, Engine: "mptcp_bond", DefaultObjective: "balanced", AllowChange: "never", MarkBase: "0x100",
		HealthCheck: MultiWANHealthCheck{IntervalS: 5, Down: 2, Up: 2, TrackIPs: []string{"192.0.2.1"}},
		Sampler:     MultiWANSampler{WindowS: 60, MinSamples: 2},
		Eligibility: MultiWANEligibility{MinSamples: 2, MaxLossPct: 20, WeightMax: 100},
		Uplinks:     []MultiWANUplink{{ID: "uplink-a", Label: "A", Source: "plain"}, {ID: "uplink-b", Label: "B", Source: "plain"}},
		Objectives:  []MultiWANObjective{{ID: "balanced", Label: "Balanced", Mode: "balanced"}},
	}
	cfg.MPTCPBonding = MPTCPBondingConfig{
		Enabled: true, Policy: "guest_only", Server: "192.0.2.20:443", Method: "chacha20-ietf-poly1305", Password: plannerCredential,
		Uplinks:  []MPTCPUplinkConfig{{Interface: "uplink-a", Address: "192.0.2.10"}, {Interface: "uplink-b"}},
		Subflows: 2, SteeringCIDR: "198.51.100.0/24", SocksPort: 1081, TproxyPort: 1082, FwMark: "0x1", FwMarkTable: 100,
	}
	return cfg
}

func TestDisabledMPTCPBuildsNoOpPlan(t *testing.T) {
	cfg := *NewDefaultConfig()
	plan, err := BuildMPTCPPlan(cfg.MPTCPBonding, cfg.MultiWAN)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Enabled || len(plan.Routes) != 0 || len(plan.Rules) != 0 || len(plan.Endpoints) != 0 || plan.Proxy != nil {
		t.Fatalf("disabled default must be a no-op plan: %#v", plan)
	}
}

func TestMPTCPPlanIsPureOwnedAndNeverLeaksSecret(t *testing.T) {
	cfg := validPlannerConfig()
	before := cfg
	plan, err := BuildMPTCPPlan(cfg.MPTCPBonding, cfg.MultiWAN)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, before) {
		t.Fatal("planning mutated persisted configuration")
	}
	if len(plan.Endpoints) != 2 || len(plan.Rules) != 1 || len(plan.Routes) != 1 || plan.Proxy == nil {
		t.Fatalf("incomplete MPTCP plan: %#v", plan)
	}
	for _, endpoint := range plan.Endpoints {
		if endpoint.OwnerTag != mptcpPlanOwner {
			t.Fatalf("endpoint must be explicitly owned: %#v", endpoint)
		}
	}
	for _, rule := range plan.Rules {
		if rule.OwnerTag != mptcpPlanOwner {
			t.Fatalf("rule must be explicitly owned: %#v", rule)
		}
	}
	if rendered := plan.EndpointReference + strings.Join(plan.SelectedUplinks, ","); strings.Contains(rendered, plannerCredential) {
		t.Fatal("plan leaked MPTCP credential")
	}
}

func TestMPTCPPlannerRejectsUnsafeOrInconsistentIntent(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"missing secret", func(c *Config) { c.MPTCPBonding.Password = "" }, "password"},
		{"one uplink", func(c *Config) { c.MPTCPBonding.Uplinks = c.MPTCPBonding.Uplinks[:1] }, "at least two"},
		{"unknown uplink", func(c *Config) { c.MPTCPBonding.Uplinks[1].Interface = "not-declared" }, "not declared"},
		{"wrong engine", func(c *Config) { c.MultiWAN.Engine = "mwan3" }, "engine=mptcp_bond"},
		{"mark table missing", func(c *Config) { c.MPTCPBonding.FwMarkTable = 0 }, "fwmark"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validPlannerConfig()
			tc.mutate(&cfg)
			_, err := BuildMPTCPPlan(cfg.MPTCPBonding, cfg.MultiWAN)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestMPTCPPlanTransportShapeIsSchemaBacked(t *testing.T) {
	cfg := NewDefaultConfig()
	if cfg.MPTCPBonding.Transport != "advertised-address" {
		t.Fatalf("unexpected MPTCP transport default %q", cfg.MPTCPBonding.Transport)
	}
	root := findField(GetConfigSchema(), "mptcp_bonding")
	field := findField(root.Children, "transport")
	if field == nil || !field.Editable || !reflect.DeepEqual(field.Enum, []string{"advertised-address", "proxy-terminated"}) {
		t.Fatalf("MPTCP transport schema drift: %#v", field)
	}
}

func TestNetworkIntentIsAtomicAcrossTransportAndMPTCP(t *testing.T) {
	cfg := validPlannerConfig()
	if err := ValidateNetworkIntent(cfg); err != nil {
		t.Fatalf("valid network intent rejected: %v", err)
	}
	cfg.FIPSUnderlay = FIPSUnderlayUDPOverBond
	if err := ValidateNetworkIntent(cfg); err == nil || !strings.Contains(err.Error(), "mptcp_fips") {
		t.Fatalf("transport violation was not retained: %v", err)
	}
}
