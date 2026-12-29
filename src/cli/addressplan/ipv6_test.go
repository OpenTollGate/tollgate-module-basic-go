package addressplan

import (
	"strings"
	"testing"
	"time"
)

func TestIPv6LocalAndReservationCollisions(t *testing.T) {
	raw := RawData{
		UCINetwork: "network.guest='interface'\nnetwork.guest.device='br-lan'\nnetwork.guest.ipaddr='192.168.1.1'\nnetwork.guest.netmask='255.255.255.0'\nnetwork.guest.ip6addr='fd00:1::1/64'\n" +
			"network.private='interface'\nnetwork.private.device='br-private'\nnetwork.private.ipaddr='10.90.90.1'\nnetwork.private.netmask='255.255.255.0'\nnetwork.private.ip6addr='fd00:1::2/64'\n",
		UCITollgate: "tollgate.address_plan='address_plan'\ntollgate.address_plan.reserved_cidr='fd00:1::/64'\ntollgate.address_plan.reserved_gateway='fd00:2::1'\n",
		IPAddr:      "2: br-lan    inet 192.168.1.1/24 scope global br-lan\n3: br-private inet 10.90.90.1/24 scope global br-private\n",
	}
	plan := Build(raw)
	codes := map[string]bool{}
	for _, c := range plan.Conflicts {
		codes[c.Code] = true
	}
	for _, want := range []string{"local-subnet-overlap", "reserved-range-overlap"} {
		if !codes[want] {
			t.Errorf("IPv6 plan missing %s; conflicts=%#v", want, plan.Conflicts)
		}
	}
}

func TestIPv6RuntimeUpstreamCollisionWithLocal(t *testing.T) {
	raw := RawData{
		UCINetwork: "network.private='interface'\nnetwork.private.device='br-private'\nnetwork.private.ipaddr='10.90.90.1'\nnetwork.private.netmask='255.255.255.0'\nnetwork.private.ip6addr='fd00:10::1/64'\n",
		IPAddr:     "2: br-private inet 10.90.90.1/24 scope global br-private\n",
		IP6Addr:    "2: br-private inet6 fd00:10::1/64 scope global\n3: wan0 inet6 fd00:10::2/64 scope global\n",
	}
	plan := Build(raw)
	found := false
	for _, c := range plan.Conflicts {
		if c.Code == "management-upstream-overlap" || c.Code == "local-upstream-overlap" {
			found = true
		}
	}
	if !found {
		t.Fatalf("IPv6 runtime upstream overlap not detected: %#v", plan.Conflicts)
	}
}

func TestStagedApplyPreservesPrivateGuestAndVLANConfig(t *testing.T) {
	raw := stagedTestRaw()
	raw.UCINetwork += "network.private='interface'\nnetwork.private.device='br-private'\nnetwork.private.ipaddr='10.90.90.1'\nnetwork.private.netmask='255.255.255.0'\n" +
		"network.guest='interface'\nnetwork.guest.device='br-guest'\nnetwork.guest.ipaddr='172.16.1.1'\nnetwork.guest.netmask='255.255.255.0'\n" +
		"network.iot='interface'\nnetwork.iot.device='br-iot.20'\nnetwork.iot.ipaddr='10.20.0.1'\nnetwork.iot.netmask='255.255.255.0'\n"
	plan, err := BuildStagedApply(raw, DesiredReservations{ReservedCIDRs: []string{"192.168.2.0/24"}}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan.ApplyScript, "network.") || strings.Contains(plan.RollbackScript, "network.") || strings.Contains(plan.ApplyScript, "wireless") {
		t.Fatalf("staged apply must not mutate private/guest/VLAN network config:\n%s", plan.ApplyScript)
	}
	if _, err := BuildStagedApply(raw, DesiredReservations{ReservedCIDRs: []string{"10.90.90.0/24"}}, 30*time.Second); err == nil {
		t.Fatal("reservation colliding with private bridge accepted")
	}
	if _, err := BuildStagedApply(raw, DesiredReservations{ReservedCIDRs: []string{"10.20.0.0/24"}}, 30*time.Second); err == nil {
		t.Fatal("reservation colliding with VLAN subnet accepted")
	}
}
