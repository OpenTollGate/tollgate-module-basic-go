package addressplan

import (
	"strings"
	"testing"
)

func fixtureRaw() RawData {
	return RawData{
		UCINetwork: `
network.lan=interface
network.lan.device='br-lan'
network.lan.proto='static'
network.lan.ipaddr='192.168.1.1'
network.lan.netmask='255.255.255.0'
network.private=interface
network.private.device='br-private'
network.private.proto='static'
network.private.ipaddr='192.168.2.1'
network.private.netmask='255.255.255.0'
network.wan=interface
network.wan.proto='dhcp'
`,
		UCIDHCP: `
dhcp.lan=dhcp
dhcp.lan.interface='lan'
dhcp.lan.start='100'
dhcp.lan.limit='150'
dhcp.lan.leasetime='12h'
dhcp.private=dhcp
dhcp.private.interface='private'
dhcp.private.start='100'
dhcp.private.limit='150'
dhcp.private.leasetime='12h'
`,
		UCITollgate: `
tollgate.address_plan=address_plan
tollgate.address_plan.reserved_cidr='192.168.2.0/24'
tollgate.address_plan.reserved_gateway='192.168.2.1'
`,
		IPAddr: `
1: lo    inet 127.0.0.1/8 scope host lo
2: br-lan    inet 192.168.1.1/24 scope global br-lan
3: br-private    inet 192.168.2.1/24 scope global br-private
4: phy1-sta0    inet 192.168.2.134/24 scope global phy1-sta0
`,
		IPRoute: `default via 192.168.2.1 dev phy1-sta0 proto dhcp src 192.168.2.134 metric 600
`,
	}
}

func conflictCodes(p Plan) []string {
	codes := make([]string, 0, len(p.Conflicts))
	for _, c := range p.Conflicts {
		codes = append(codes, c.Code)
	}
	return codes
}

func hasCode(p Plan, code string) bool {
	for _, c := range p.Conflicts {
		if c.Code == code {
			return true
		}
	}
	return false
}

func TestBuildFlagsReservedGatewayCollisionFixture(t *testing.T) {
	plan := Build(fixtureRaw())
	if plan.Clear {
		t.Fatalf("expected collisions for 192.168.2.1 fixture, got clear plan: %+v", plan)
	}
	if !hasCode(plan, "management-upstream-overlap") {
		t.Errorf("missing management-upstream-overlap, codes=%v", conflictCodes(plan))
	}
	if !hasCode(plan, "reserved-range-overlap") {
		t.Errorf("missing reserved-range-overlap, codes=%v", conflictCodes(plan))
	}
	if !hasCode(plan, "reserved-gateway-overlap") {
		t.Errorf("missing reserved-gateway-overlap, codes=%v", conflictCodes(plan))
	}
	for _, c := range plan.Conflicts {
		if c.Code == "management-upstream-overlap" && !strings.Contains(c.Remediation, "tollgate network private set-address") {
			t.Errorf("management conflict remediation should include pin command: %q", c.Remediation)
		}
	}
}

func TestBuildClearWhenSubnetsDisjointFromUpstreamAndReservations(t *testing.T) {
	raw := RawData{
		UCINetwork: `
network.lan=interface
network.lan.device='br-lan'
network.lan.ipaddr='192.168.1.1'
network.lan.netmask='255.255.255.0'
network.private=interface
network.private.device='br-private'
network.private.ipaddr='192.168.97.1'
network.private.netmask='255.255.255.0'
`,
		UCIDHCP: `
dhcp.lan=dhcp
dhcp.lan.interface='lan'
dhcp.lan.start='100'
dhcp.lan.limit='150'
dhcp.private=dhcp
dhcp.private.interface='private'
dhcp.private.start='100'
dhcp.private.limit='150'
`,
		UCITollgate: `
tollgate.address_plan=address_plan
tollgate.address_plan.reserved_cidr='192.168.2.0/24' '192.168.50.0/24'
tollgate.address_plan.reserved_gateway='192.168.2.1'
`,
		IPAddr: `
2: br-lan    inet 192.168.1.1/24 scope global br-lan
3: br-private    inet 192.168.97.1/24 scope global br-private
4: phy1-sta0    inet 10.249.238.92/24 scope global phy1-sta0
`,
		IPRoute: `default via 10.249.238.174 dev phy1-sta0 proto dhcp src 10.249.238.92 metric 600
`,
	}
	plan := Build(raw)
	if !plan.Clear {
		t.Fatalf("expected clear plan, got conflicts: %+v", plan.Conflicts)
	}
	if len(plan.Reservations) != 3 {
		t.Errorf("reservations = %d, want 3: %+v", len(plan.Reservations), plan.Reservations)
	}
	// Management entry and DHCP range should be visible.
	var sawMgmt, sawDHCPRange, sawUpstream bool
	for _, e := range plan.Entries {
		if e.Role == "management" && e.CIDR == "192.168.97.0/24" {
			sawMgmt = true
		}
		if e.Role == "dhcp" && e.Interface == "private" && strings.Contains(e.Range, "192.168.97.100") && strings.Contains(e.Range, "192.168.97.249") {
			sawDHCPRange = true
		}
		if e.Role == "upstream" && e.Gateway == "10.249.238.174" && e.CIDR == "10.249.238.0/24" {
			sawUpstream = true
		}
	}
	if !sawMgmt || !sawDHCPRange || !sawUpstream {
		t.Errorf("entries missing expected rows (mgmt=%v dhcpRange=%v upstream=%v): %+v", sawMgmt, sawDHCPRange, sawUpstream, plan.Entries)
	}
}

func TestBuildFlagsReservedOnlyCollisionWithoutUpstream(t *testing.T) {
	raw := RawData{
		UCINetwork: `
network.lan=interface
network.lan.device='br-lan'
network.lan.ipaddr='192.168.1.1'
network.lan.netmask='255.255.255.0'
network.private=interface
network.private.device='br-private'
network.private.ipaddr='192.168.2.1'
network.private.netmask='255.255.255.0'
`,
		UCITollgate: `
tollgate.address_plan=address_plan
tollgate.address_plan.reserved_gateway='192.168.2.1'
`,
	}
	plan := Build(raw)
	if !hasCode(plan, "reserved-gateway-overlap") {
		t.Fatalf("expected reserved-gateway-overlap, codes=%v conflicts=%+v", conflictCodes(plan), plan.Conflicts)
	}
}

func TestBuildFlagsDHCPPoolOutsideSubnetAndOverlappingReservation(t *testing.T) {
	raw := RawData{
		UCINetwork: `
network.lan=interface
network.lan.device='br-lan'
network.lan.ipaddr='192.168.1.1'
network.lan.netmask='255.255.255.0'
`,
		UCIDHCP: `
dhcp.lan=dhcp
dhcp.lan.interface='lan'
dhcp.lan.start='200'
dhcp.lan.limit='100'
`,
		UCITollgate: `
tollgate.address_plan=address_plan
tollgate.address_plan.reserved_cidr='192.168.1.200/28'
`,
	}
	plan := Build(raw)
	if !hasCode(plan, "dhcp-outside-subnet") {
		t.Errorf("expected dhcp-outside-subnet, codes=%v", conflictCodes(plan))
	}
	if !hasCode(plan, "dhcp-overlap") {
		t.Errorf("expected dhcp-overlap, codes=%v", conflictCodes(plan))
	}
}

func TestBuildInvalidReservationAndDuplicateGateway(t *testing.T) {
	raw := RawData{
		UCINetwork: `
network.lan=interface
network.lan.device='br-lan'
network.lan.ipaddr='192.168.1.1'
network.lan.netmask='255.255.255.0'
network.private=interface
network.private.device='br-private'
network.private.ipaddr='192.168.1.1'
network.private.netmask='255.255.255.0'
`,
		UCITollgate: `
tollgate.address_plan=address_plan
tollgate.address_plan.reserved_cidr='not-a-cidr'
`,
	}
	plan := Build(raw)
	if !hasCode(plan, "duplicate-gateway") {
		t.Errorf("expected duplicate-gateway, codes=%v", conflictCodes(plan))
	}
	if !hasCode(plan, "local-subnet-overlap") {
		t.Errorf("expected local-subnet-overlap, codes=%v", conflictCodes(plan))
	}
	if !hasCode(plan, "invalid-reservation") {
		t.Errorf("expected invalid-reservation, codes=%v", conflictCodes(plan))
	}
}

func TestBuildEmptyInputIsClearAndNonNilSlices(t *testing.T) {
	plan := Build(RawData{})
	if !plan.Clear || plan.Entries == nil || plan.Reservations == nil || plan.Conflicts == nil {
		t.Fatalf("empty plan must be clear with non-nil slices: %+v", plan)
	}
	if !strings.Contains(plan.Summary(), "clear") {
		t.Errorf("summary = %q", plan.Summary())
	}
}

func TestParseUCIHandlesQuotedListsAndTypedSection(t *testing.T) {
	secs := parseUCI("tollgate.address_plan=address_plan\ntollgate.address_plan.reserved_cidr='192.168.2.0/24' '10.0.0.0/8'\n")
	sec := secs["address_plan"]
	if sec == nil || sec.Type != "address_plan" {
		t.Fatalf("section not parsed: %+v", secs)
	}
	if got := sec.Options["reserved_cidr"]; len(got) != 2 || got[0] != "192.168.2.0/24" || got[1] != "10.0.0.0/8" {
		t.Errorf("reserved_cidr = %#v", got)
	}
}

func TestCollectUsesCommandRunner(t *testing.T) {
	saved := commandRunner
	defer func() { commandRunner = saved }()
	raw := fixtureRaw()
	outputs := map[string]string{
		"network":  raw.UCINetwork,
		"dhcp":     raw.UCIDHCP,
		"tollgate": raw.UCITollgate,
	}
	commandRunner = func(name string, args ...string) string {
		if name == "uci" && len(args) >= 3 && args[1] == "show" {
			return outputs[args[2]]
		}
		if name == "ip" && len(args) > 0 && args[0] == "-4" {
			return raw.IPAddr
		}
		if name == "ip" && len(args) > 0 && args[0] == "route" {
			return raw.IPRoute
		}
		return ""
	}
	plan := Collect()
	if plan.Clear || !hasCode(plan, "management-upstream-overlap") {
		t.Fatalf("Collect did not detect fixture collision: %+v", plan)
	}
}
