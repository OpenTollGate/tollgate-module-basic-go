package mptcp_bonding

import (
	"strings"
	"testing"
)

func TestPostReconcileHealthDisabledIsStrictNoOp(t *testing.T) {
	if got := (&Config{}).PostReconcileHealthScript(); got != "" {
		t.Fatalf("disabled health check must render nothing, got %q", got)
	}
	var nilConfig *Config
	if got := nilConfig.PostReconcileHealthScript(); got != "" {
		t.Fatalf("nil health check must render nothing, got %q", got)
	}
}

func TestPostReconcileHealthVerifiesOwnedIdentityAndDirectRoute(t *testing.T) {
	c := validConfig()
	c.Uplinks = []Uplink{{Interface: "wan-a", Address: "192.0.2.10"}, {Interface: "wan-b", Address: "198.51.100.10"}}
	s := c.PostReconcileHealthScript()
	for _, required := range []string{
		"read-only post-reconcile health verification",
		"mptcp-bonding-owned-endpoints",
		"desired endpoint has no owned identity",
		"owned endpoint identity is not live",
		"ip mptcp endpoint show",
		"ip route show default",
		"owned endpoint health verified",
	} {
		if !strings.Contains(s, required) {
			t.Errorf("health check missing %q:\n%s", required, s)
		}
	}
	for _, forbidden := range []string{
		"endpoint add", "endpoint delete", "endpoint flush", "limits set",
		"route add", "route del", "rule add", "rule del",
		"uci ", "fw4 ", "nft ", "ss-server", c.Password,
	} {
		if strings.Contains(s, forbidden) {
			t.Errorf("read-only health check contains forbidden %q:\n%s", forbidden, s)
		}
	}
}

func TestPostReconcileHealthDoesNotClaimTrafficAggregation(t *testing.T) {
	c := validConfig()
	s := c.PostReconcileHealthScript()
	if strings.Contains(s, "aggregation verified") || strings.Contains(s, "throughput verified") {
		t.Fatalf("structural endpoint checks must not claim live traffic aggregation:\n%s", s)
	}
}
