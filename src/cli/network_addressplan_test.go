package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/cli/addressplan"
)

func installAddressPlanShims(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	uci := `#!/bin/sh
q=0
[ "${1:-}" = "-q" ] && { q=1; shift; }
if [ "${1:-}" = "show" ]; then
  case "$2" in
    network)
      cat <<'EOF'
network.lan=interface
network.lan.device='br-lan'
network.lan.ipaddr='192.168.1.1'
network.lan.netmask='255.255.255.0'
network.private=interface
network.private.device='br-private'
network.private.ipaddr='192.168.2.1'
network.private.netmask='255.255.255.0'
EOF
      ;;
    dhcp)
      cat <<'EOF'
dhcp.lan=dhcp
dhcp.lan.interface='lan'
dhcp.lan.start='100'
dhcp.lan.limit='150'
dhcp.private=dhcp
dhcp.private.interface='private'
dhcp.private.start='100'
dhcp.private.limit='150'
EOF
      ;;
    tollgate)
      cat <<'EOF'
tollgate.address_plan=address_plan
tollgate.address_plan.reserved_cidr='192.168.2.0/24'
tollgate.address_plan.reserved_gateway='192.168.2.1'
EOF
      ;;
  esac
fi
exit 0
`
	ip := `#!/bin/sh
if [ "${1:-}" = "-4" ]; then
  cat <<'EOF'
2: br-lan    inet 192.168.1.1/24 scope global br-lan
3: br-private    inet 192.168.2.1/24 scope global br-private
4: phy1-sta0    inet 192.168.2.134/24 scope global phy1-sta0
EOF
elif [ "${1:-}" = "route" ]; then
  echo "default via 192.168.2.1 dev phy1-sta0 proto dhcp src 192.168.2.134 metric 600"
fi
exit 0
`
	for name, body := range map[string]string{"uci": uci, "ip": ip} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatalf("write %s shim: %v", name, err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestNetworkAddressPlanDispatchReportsCollisions(t *testing.T) {
	installAddressPlanShims(t)
	s := &CLIServer{}
	resp := s.handleNetworkCommand([]string{"address-plan"}, nil)
	if !resp.Success {
		t.Fatalf("address-plan failed: %s", resp.Error)
	}
	plan, ok := resp.Data.(addressplan.Plan)
	if !ok {
		t.Fatalf("data type = %T, want addressplan.Plan", resp.Data)
	}
	if plan.Clear {
		t.Fatalf("expected collision plan, got clear: %+v", plan)
	}
	if !strings.Contains(resp.Message, "conflict") {
		t.Errorf("message should name conflicts: %q", resp.Message)
	}
	codes := map[string]bool{}
	for _, c := range plan.Conflicts {
		codes[c.Code] = true
	}
	for _, want := range []string{"management-upstream-overlap", "reserved-range-overlap", "reserved-gateway-overlap"} {
		if !codes[want] {
			t.Errorf("missing conflict %q in %+v", want, plan.Conflicts)
		}
	}
}

func TestNetworkAddressPlanIsReadOnly(t *testing.T) {
	installAddressPlanShims(t)
	// Replace uci with a recording shim that fails on any non-show command so
	// the test proves the address-plan command never mutates config.
	dir := t.TempDir()
	log := filepath.Join(dir, "uci.log")
	uci := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$*" in
  *"show"*) exit 0 ;;
  *) echo "unexpected mutation: $*" >&2; exit 9 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "uci"), []byte(uci), 0o755); err != nil {
		t.Fatalf("write uci shim: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	s := &CLIServer{}
	if resp := s.handleNetworkCommand([]string{"address-plan"}, nil); !resp.Success {
		t.Fatalf("address-plan failed: %s", resp.Error)
	}
	body, _ := os.ReadFile(log)
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if line != "" && !strings.Contains(line, "show") {
			t.Fatalf("address-plan invoked mutating uci command: %q", line)
		}
	}
}
