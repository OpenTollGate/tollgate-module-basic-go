package wireless_gateway_manager

import "testing"

func TestValidateExplicitGuestSSIDRefusesEmptyAndUnsafe(t *testing.T) {
	for _, bad := range []string{"", "   ", "bad\nssid", "bad\tsid", string(make([]byte, 33))} {
		if err := ValidateExplicitGuestSSID(bad); err == nil {
			t.Fatalf("unsafe/empty SSID %q accepted", bad)
		}
	}
	if err := ValidateExplicitGuestSSID("!TollGate-TEST"); err != nil {
		t.Fatalf("explicit valid SSID refused: %v", err)
	}
}

func TestPlanGuestSSIDTargetsOnlyGuestSectionsAndPreservesPrivate(t *testing.T) {
	uci := "wireless.tollgate_2g_open='wifi-iface'\n" +
		"wireless.tollgate_2g_open.mode='ap'\n" +
		"wireless.tollgate_2g_open.network='lan'\n" +
		"wireless.tollgate_2g_open.ssid='old'\n" +
		"wireless.tollgate_5g_open='wifi-iface'\n" +
		"wireless.tollgate_5g_open.mode='ap'\n" +
		"wireless.tollgate_5g_open.network='guest'\n" +
		"wireless.private_radio0='wifi-iface'\n" +
		"wireless.private_radio0.mode='ap'\n" +
		"wireless.private_radio0.network='private'\n" +
		"wireless.private_radio0.ssid='Private-Test'\n"
	plans, err := PlanGuestSSID(uci, "Explicit-Guest", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 2 {
		t.Fatalf("plans = %#v, want both guest radios", plans)
	}
	for _, plan := range plans {
		if plan.Section == "private_radio0" || plan.SSID != "Explicit-Guest" || !plan.IgnoreBroadcast {
			t.Fatalf("bad guest plan: %#v", plan)
		}
	}
}

func TestPlanGuestSSIDFailsClosedWithoutGuestAP(t *testing.T) {
	uci := "wireless.private_radio0='wifi-iface'\n" +
		"wireless.private_radio0.mode='ap'\n" +
		"wireless.private_radio0.network='private'\n"
	if _, err := PlanGuestSSID(uci, "Explicit-Guest", false); err == nil {
		t.Fatal("planned guest changes without any guest AP section")
	}
	if _, err := PlanGuestSSID(uci, "", false); err == nil {
		t.Fatal("empty SSID was auto-selected")
	}
}
