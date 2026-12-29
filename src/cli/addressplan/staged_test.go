package addressplan

import (
	"os"
	"os/exec"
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
		"uci -q export tollgate > \"$backup\"",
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
	for _, want := range []string{"uci -q import tollgate < \"$backup\"", "uci commit tollgate", "rm -f \"$token\""} {
		if !strings.Contains(plan.RollbackScript, want) {
			t.Errorf("rollback script missing %q:\n%s", want, plan.RollbackScript)
		}
	}
	if !strings.Contains(plan.ConfirmScript, "rm -f \"$state_dir/address-plan-rollback.pending\" \"$state_dir/address-plan-backup.uci\"") {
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

const mockUCIScript = `#!/bin/sh
log=${MOCK_UCI_LOG:?}
echo "ARGS=$*" >> "$log"
case "$*" in
  *"export tollgate"*) echo "tollgate.address_plan='address_plan'";;
  *"import tollgate"*) content=$(cat); echo "IMPORT=$content" >> "$log";;
esac
exit 0
`

func TestStagedApplyRollbackAndConfirmWithMockedUCI(t *testing.T) {
	dir := t.TempDir()
	binDir := dir + "/bin"
	stateDir := dir + "/state"
	logPath := dir + "/uci.log"
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binDir+"/uci", []byte(mockUCIScript), 0755); err != nil {
		t.Fatal(err)
	}
	plan, err := BuildStagedApply(stagedTestRaw(), DesiredReservations{ReservedCIDRs: []string{"192.168.2.0/24"}}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	run := func(script string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+":"+os.Getenv("PATH"),
			"TOLLGATE_ADDRESS_PLAN_STATE_DIR="+stateDir,
			"MOCK_UCI_LOG="+logPath,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
	}
	run(plan.ApplyScript)
	logRaw, _ := os.ReadFile(logPath)
	logText := string(logRaw)
	for _, want := range []string{
		"ARGS=-q export tollgate",
		"ARGS=-q delete tollgate.address_plan",
		"ARGS=set tollgate.address_plan=address_plan",
		"ARGS=add_list tollgate.address_plan.reserved_cidr=192.168.2.0/24",
		"ARGS=commit tollgate",
	} {
		if !strings.Contains(logText, want) {
			t.Errorf("uci log missing %q:\n%s", want, logText)
		}
	}
	for _, forbidden := range []string{" wireless", " network", " dhcp", "firewall", "nft"} {
		if strings.Contains(logText, forbidden) {
			t.Errorf("uci apply touched unrelated config %q:\n%s", forbidden, logText)
		}
	}
	token, err := os.ReadFile(stateDir + "/address-plan-rollback.pending")
	if err != nil || !strings.Contains(string(token), "window_seconds=30") {
		t.Fatalf("rollback token missing/wrong: %q err=%v", token, err)
	}
	backup, err := os.ReadFile(stateDir + "/address-plan-backup.uci")
	if err != nil || !strings.Contains(string(backup), "address_plan") {
		t.Fatalf("rollback backup missing/wrong: %q err=%v", backup, err)
	}
	run(plan.RollbackScript)
	logRaw, _ = os.ReadFile(logPath)
	if !strings.Contains(string(logRaw), "ARGS=-q import tollgate") || !strings.Contains(string(logRaw), "IMPORT=tollgate.address_plan='address_plan'") {
		t.Fatalf("rollback did not import backup:\n%s", logRaw)
	}
	if _, err := os.Stat(stateDir + "/address-plan-rollback.pending"); !os.IsNotExist(err) {
		t.Fatalf("rollback token not removed: %v", err)
	}
	run(plan.ApplyScript)
	run(plan.ConfirmScript)
	for _, name := range []string{"address-plan-rollback.pending", "address-plan-backup.uci"} {
		if _, err := os.Stat(stateDir + "/" + name); !os.IsNotExist(err) {
			t.Errorf("%s not removed after confirm", name)
		}
	}
}
