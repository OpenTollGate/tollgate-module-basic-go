package addressplan

import (
	"strings"
	"testing"
	"time"
)

func stagedTestRaw() RawData {
	return RawData{
		UCINetwork: "network.lan='interface'\nnetwork.lan.device='br-lan'\nnetwork.lan.ipaddr='192.168.1.1'\nnetwork.lan.netmask='255.255.255.0'\n",
		UCIDHCP:    "dhcp.lan='dhcp'\ndhcp.lan.interface='lan'\ndhcp.lan.start='100'\ndhcp.lan.limit='150'\n",
		IPAddr:     "2: br-lan    inet 192.168.1.1/24 scope global br-lan\n",
		IPRoute:    "default via 192.0.2.1 dev wan0\n",
	}
}

func TestStagedApplyRequiresNoCollisionAndProducesBoundedScripts(t *testing.T) {
	plan, err := BuildStagedApply(stagedTestRaw(), DesiredReservations{
		ReservedCIDRs:    []string{"192.168.2.0/24"},
		ReservedGateways: []string{"192.168.2.1"},
	}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Changed || plan.WindowSeconds != 30 || !plan.Plan.Clear {
		t.Fatalf("unexpected staged plan: %#v", plan)
	}
	for _, want := range []string{
		"uci -q export tollgate > /etc/tollgate/address-plan-backup.uci",
		"uci -q delete tollgate.address_plan",
		"uci set tollgate.address_plan=address_plan",
		"uci add_list tollgate.address_plan.reserved_cidr='192.168.2.0/24'",
		"uci add_list tollgate.address_plan.reserved_gateway='192.168.2.1'",
		"uci commit tollgate",
		"address-plan-rollback.pending",
	} {
		if !strings.Contains(plan.ApplyScript, want) {
			t.Errorf("apply script missing %q:\n%s", want, plan.ApplyScript)
		}
	}
	for _, forbidden := range []string{"wireless", "network.", "dhcp.", "nft", "firewall", "reboot", "rm -rf"} {
		if strings.Contains(plan.ApplyScript, forbidden) {
			t.Errorf("apply script unexpectedly touches %q:\n%s", forbidden, plan.ApplyScript)
		}
	}
	for _, want := range []string{"uci -q import tollgate < /etc/tollgate/address-plan-backup.uci", "uci commit tollgate", "rm -f /etc/tollgate/address-plan-rollback.pending"} {
		if !strings.Contains(plan.RollbackScript, want) {
			t.Errorf("rollback script missing %q:\n%s", want, plan.RollbackScript)
		}
	}
	if !strings.Contains(plan.ConfirmScript, "rm -f /etc/tollgate/address-plan-rollback.pending") {
		t.Fatalf("confirm script must clear rollback token: %s", plan.ConfirmScript)
	}
}

func TestStagedApplyNoOpAndRefusals(t *testing.T) {
	raw := stagedTestRaw()
	raw.UCITollgate = "tollgate.address_plan='address_plan'\ntollgate.address_plan.reserved_cidr='192.168.2.0/24'\n"
	noop, err := BuildStagedApply(raw, DesiredReservations{ReservedCIDRs: []string{"192.168.2.0/24"}}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if noop.Changed || noop.ApplyScript != "" || noop.RollbackScript != "" {
		t.Fatalf("identical reservations must be no-op: %#v", noop)
	}
	if _, err := BuildStagedApply(stagedTestRaw(), DesiredReservations{ReservedCIDRs: []string{"192.168.1.0/24"}}, 30*time.Second); err == nil {
		t.Fatal("colliding reserved CIDR accepted")
	}
	for _, bad := range []DesiredReservations{
		{ReservedCIDRs: []string{"not-a-cidr"}},
		{ReservedGateways: []string{"999.1.1.1"}},
		{ReservedCIDRs: []string{"192.168.2.0/24'; rm -rf /"}},
	} {
		if _, err := BuildStagedApply(stagedTestRaw(), bad, 30*time.Second); err == nil {
			t.Fatalf("unsafe reservation accepted: %#v", bad)
		}
	}
	for _, window := range []time.Duration{0, MinStagedWindow - time.Second, MaxStagedWindow + time.Second} {
		if _, err := BuildStagedApply(stagedTestRaw(), DesiredReservations{ReservedCIDRs: []string{"192.168.2.0/24"}}, window); err == nil {
			t.Fatalf("window %s accepted", window)
		}
	}
}

func TestStagedTimerIsBoundedAndConfirmable(t *testing.T) {
	now := time.Unix(100, 0)
	timer, err := NewStagedTimer(now, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !timer.Armed() || timer.Expired(now) || !timer.Expired(now.Add(20*time.Second)) {
		t.Fatal("timer did not expire at bound")
	}
	timer.Confirm()
	if timer.Armed() || timer.Expired(now.Add(time.Hour)) {
		t.Fatal("confirmed timer still expires")
	}
	for _, window := range []time.Duration{0, MinStagedWindow / 2, MaxStagedWindow + time.Second} {
		if _, err := NewStagedTimer(now, window); err == nil {
			t.Fatalf("window %s accepted", window)
		}
	}
}
