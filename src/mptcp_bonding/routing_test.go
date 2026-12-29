package mptcp_bonding

import (
	"strings"
	"testing"
)

func TestRoutingApplyScriptEmptyWhenDisabledOrNoTunnels(t *testing.T) {
	c := validConfig()
	c.Tunnels = nil
	if got := c.RoutingApplyScript(); got != "" {
		t.Fatalf("no-tunnel config rendered routing script: %q", got)
	}
	c = validConfig()
	c.Enabled = false
	c.Tunnels = wgTestConfigFixed().Tunnels
	if got := c.RoutingApplyScript(); got != "" {
		t.Fatalf("disabled config rendered routing script: %q", got)
	}
	var nilCfg *Config
	if got := nilCfg.RoutingApplyScript(); got != "" {
		t.Fatalf("nil config rendered routing script: %q", got)
	}
}

func TestRoutingApplyScriptOwnsRoutesAndRulesOnlyByRecordedIdentity(t *testing.T) {
	c := wgTestConfigFixed()
	s := c.RoutingApplyScript()
	for _, want := range []string{
		"mptcp-bonding-owned-routing",
		"route add default via ",
		"dev ",
		"table 201",
		"table 202",
		"rule add fwmark 0x2001 lookup 201",
		"rule add fwmark 0x2002 lookup 202",
		"refusing to alter foreign route",
		"refusing to alter foreign rule",
		"retaining prior ownership state",
		"ip route del default via",
		"ip rule del fwmark",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("routing script missing %q:\n%s", want, s)
		}
	}
	for _, forbidden := range []string{
		"ip route flush", "ip rule flush", "route replace default",
		"rule del all", "endpoint flush", "PrivateKey", "fixture-key",
	} {
		if strings.Contains(s, forbidden) {
			t.Errorf("routing script contains forbidden %q:\n%s", forbidden, s)
		}
	}
}

func TestRoutingApplyScriptRendersDeterministicOrder(t *testing.T) {
	c := wgTestConfigFixed()
	if a, b := c.RoutingApplyScript(), c.RoutingApplyScript(); a != b {
		t.Fatal("routing script must be deterministic")
	}
}

func TestRoutingApplyScriptDoesNotRunForEndpointOnlyConfig(t *testing.T) {
	c := validConfig()
	if got := c.RoutingApplyScript(); got != "" {
		t.Fatalf("endpoint-only config must not render route/rule script: %q", got)
	}
}
