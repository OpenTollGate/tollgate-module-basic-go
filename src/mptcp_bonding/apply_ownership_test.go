package mptcp_bonding

import (
	"strings"
	"testing"
)

func TestApplyScriptRecordsOnlyExplicitlyOwnedEndpoints(t *testing.T) {
	c := validConfig()
	c.Uplinks = []Uplink{{Interface: "wan-a", Address: "192.0.2.10"}, {Interface: "wan-b", Address: "198.51.100.10"}}
	s := c.ApplyScript()
	for _, required := range []string{
		"/var/lib/tollgate/mptcp-bonding-owned-endpoints",
		"TollGate records the ID, address",
		"refusing to alter foreign endpoint",
		"printf '%s %s %s\\n' \"$new_id\"",
		"mv \"$next\" \"$state\"",
	} {
		if !strings.Contains(s, required) {
			t.Errorf("ownership-safe apply missing %q:\n%s", required, s)
		}
	}
	if strings.Contains(s, "endpoint flush") {
		t.Fatalf("apply must never flush foreign endpoints:\n%s", s)
	}
}

func TestFlushOwnedScriptNeverUsesKernelWideFlush(t *testing.T) {
	s := FlushOwnedScript()
	for _, required := range []string{
		"mptcp-bonding-owned-endpoints",
		"ip mptcp endpoint delete id \"$owned_id\" \"$owned_addr\"",
		"rm -f \"$state\"",
	} {
		if !strings.Contains(s, required) {
			t.Errorf("owned teardown missing %q:\n%s", required, s)
		}
	}
	if strings.Contains(s, "endpoint flush") {
		t.Fatalf("teardown must never use kernel-wide endpoint flush:\n%s", s)
	}
	if FlushScript() != s {
		t.Fatal("compatibility teardown must retain ownership-safe semantics")
	}
}
