package mptcp_bonding

import (
	"strings"
	"testing"
)

func TestPreflightDisabledIsStrictNoOp(t *testing.T) {
	if got := (&Config{}).PreflightScript(); got != "" {
		t.Fatalf("disabled preflight must render nothing, got %q", got)
	}
	var nilConfig *Config
	if got := nilConfig.PreflightScript(); got != "" {
		t.Fatalf("nil config preflight must render nothing, got %q", got)
	}
}

func TestPreflightChecksCapabilitiesWithoutMutatingState(t *testing.T) {
	c := validConfig()
	c.Uplinks = []Uplink{{Interface: "wan-a"}, {Interface: "wan-b"}}
	s := c.PreflightScript()
	for _, required := range []string{
		"read-only preflight",
		"/proc/sys/net/mptcp/enabled",
		"ip mptcp limits",
		"ip link show dev 'wan-a'",
		"ip link show dev 'wan-b'",
		"ip -o addr show dev 'wan-a' scope global",
		"ip route show default",
		"preflight ready",
	} {
		if !strings.Contains(s, required) {
			t.Errorf("preflight missing %q:\n%s", required, s)
		}
	}
	for _, forbidden := range []string{
		"endpoint add", "endpoint delete", "endpoint flush",
		"route add", "route del", "rule add", "rule del",
		"uci ", "fw4 ", "nft ", "ss-server", c.Password,
	} {
		if strings.Contains(s, forbidden) {
			t.Errorf("read-only preflight contains forbidden %q:\n%s", forbidden, s)
		}
	}
}

func TestPreflightQuotesConfiguredInterfaceNames(t *testing.T) {
	c := validConfig()
	c.Uplinks = []Uplink{{Interface: "wan-a"}, {Interface: "odd'name"}}
	s := c.PreflightScript()
	if !strings.Contains(s, `'odd'"'"'name'`) {
		t.Fatalf("interface name was not POSIX-shell quoted:\n%s", s)
	}
}
