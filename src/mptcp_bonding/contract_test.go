package mptcp_bonding

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const mockIPScript = `#!/bin/sh
set -u
log=${MOCK_IP_LOG:?}
state=${MOCK_IP_STATE:?}
echo "$*" >> "$log"
mkdir -p "$state"
cmd="$1 ${2:-}"
[ $# -ge 2 ] && shift 2 || shift $#
parse_route() {
  gw= dev= table=
  while [ $# -gt 0 ]; do
    case "$1" in
      via) gw="$2"; shift 2;;
      dev) dev="$2"; shift 2;;
      table) table="$2"; shift 2;;
      *) shift;;
    esac
  done
}
parse_rule() {
  mark= table=
  while [ $# -gt 0 ]; do
    case "$1" in
      fwmark) mark="$2"; shift 2;;
      lookup) table="$2"; shift 2;;
      *) shift;;
    esac
  done
}
case "$cmd" in
  "route show")
    if [ "${1:-}" = "table" ]; then cat "$state/route.${2:-}" 2>/dev/null || true
    else cat "$state/routes-default" 2>/dev/null || true; fi;;
  "route add") parse_route "$@"; printf 'default via %s dev %s\n' "$gw" "$dev" > "$state/route.$table";;
  "route del") parse_route "$@"; rm -f "$state/route.$table";;
  "rule show") cat "$state/rules" 2>/dev/null || true;;
  "rule add") parse_rule "$@"; printf 'fwmark %s lookup %s\n' "$mark" "$table" >> "$state/rules";;
  "rule del") parse_rule "$@"; [ -f "$state/rules" ] && grep -vxF "fwmark $mark lookup $table" "$state/rules" > "$state/rules.tmp" || true; [ -f "$state/rules.tmp" ] && mv "$state/rules.tmp" "$state/rules";;
  "mptcp endpoint")
    case "${1:-}" in
      show) cat "$state/endpoints" 2>/dev/null || true;;
      delete) rm -f "$state/endpoints";;
    esac;;
esac
exit 0
`

func runWithMockIP(t *testing.T, script string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	stateDir := filepath.Join(dir, "state")
	logPath := filepath.Join(dir, "ip.log")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ip"), []byte(mockIPScript), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"TOLLGATE_MPTCP_STATE_DIR="+stateDir,
		"MOCK_IP_STATE="+stateDir,
		"MOCK_IP_LOG="+logPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	logRaw, _ := os.ReadFile(logPath)
	return string(logRaw), stateDir
}

func TestRoutingAndRollbackContractsWithMockedIP(t *testing.T) {
	c := wgTestConfigFixed()
	log, stateDir := runWithMockIP(t, c.RoutingApplyScript())
	for _, want := range []string{
		"route add default via 192.168.2.1 dev lan1 table 201",
		"route add default via 10.2.0.1 dev phy0-sta0 table 202",
		"rule add fwmark 0x2001 lookup 201",
		"rule add fwmark 0x2002 lookup 202",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("mock ip log missing %q:\n%s", want, log)
		}
	}
	fb, _ := os.ReadFile(filepath.Join(stateDir, "mptcp-bonding-owned-routing"))
	if !strings.Contains(string(fb), "route|201|192.168.2.1|lan1") || !strings.Contains(string(fb), "rule|0x2002|202") {
		t.Fatalf("ownership file wrong: %s", fb)
	}

	// Foreign route in a desired table refuses before adding anything.
	foreignDir := t.TempDir()
	foreignBin := filepath.Join(foreignDir, "bin")
	foreignState := filepath.Join(foreignDir, "state")
	foreignLog := filepath.Join(foreignDir, "ip.log")
	_ = os.MkdirAll(foreignBin, 0755)
	_ = os.MkdirAll(foreignState, 0755)
	_ = os.WriteFile(filepath.Join(foreignBin, "ip"), []byte(mockIPScript), 0755)
	_ = os.WriteFile(filepath.Join(foreignState, "route.201"), []byte("default via 198.51.100.1 dev wan9\n"), 0644)
	cmd := exec.Command("/bin/sh", "-c", c.RoutingApplyScript())
	cmd.Env = append(os.Environ(),
		"PATH="+foreignBin+":"+os.Getenv("PATH"),
		"TOLLGATE_MPTCP_STATE_DIR="+foreignState,
		"MOCK_IP_STATE="+foreignState,
		"MOCK_IP_LOG="+foreignLog,
	)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("script accepted foreign route:\n%s", out)
	}
	rawLog, _ := os.ReadFile(foreignLog)
	if strings.Contains(string(rawLog), "route add") || strings.Contains(string(rawLog), "route del") {
		t.Fatalf("foreign route triggered mutation:\n%s", rawLog)
	}

	// Rollback removes only owned route/rule, preserving a foreign rule.
	rbd := t.TempDir()
	rbBin := filepath.Join(rbd, "bin")
	rbState := filepath.Join(rbd, "state")
	rbLog := filepath.Join(rbd, "ip.log")
	_ = os.MkdirAll(rbBin, 0755)
	_ = os.MkdirAll(rbState, 0755)
	_ = os.WriteFile(filepath.Join(rbBin, "ip"), []byte(mockIPScript), 0755)
	_ = os.WriteFile(filepath.Join(rbState, "route.201"), []byte("default via 192.168.2.1 dev lan1\n"), 0644)
	_ = os.WriteFile(filepath.Join(rbState, "route.999"), []byte("default via 203.0.113.99 dev foreign0\n"), 0644)
	_ = os.WriteFile(filepath.Join(rbState, "rules"), []byte("fwmark 0x2001 lookup 201\nfwmark 0xdead lookup 999\n"), 0644)
	_ = os.WriteFile(filepath.Join(rbState, "mptcp-bonding-owned-routing"), []byte("route|201|192.168.2.1|lan1\nrule|0x2001|201\n"), 0600)
	rbCmd := exec.Command("/bin/sh", "-c", c.RollbackToDirectScript())
	rbCmd.Env = append(os.Environ(),
		"PATH="+rbBin+":"+os.Getenv("PATH"),
		"TOLLGATE_MPTCP_STATE_DIR="+rbState,
		"MOCK_IP_STATE="+rbState,
		"MOCK_IP_LOG="+rbLog,
	)
	if out, err := rbCmd.CombinedOutput(); err != nil {
		t.Fatalf("rollback failed: %v\n%s", err, out)
	}
	rules, _ := os.ReadFile(filepath.Join(rbState, "rules"))
	if !strings.Contains(string(rules), "fwmark 0xdead lookup 999") || strings.Contains(string(rules), "fwmark 0x2001 lookup 201") {
		t.Fatalf("rollback rule handling wrong: %s", rules)
	}
	if _, err := os.Stat(filepath.Join(rbState, "route.999")); err != nil {
		t.Fatalf("foreign route removed: %v", err)
	}
	rawLog, _ = os.ReadFile(rbLog)
	if strings.Contains(string(rawLog), "table 999") {
		t.Fatalf("rollback touched foreign table 999:\n%s", rawLog)
	}
}
