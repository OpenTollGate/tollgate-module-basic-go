package wireless_gateway_manager

import (
	"strings"
	"testing"
)

func TestApplyGuestSSIDWritesOnlyGuestSections(t *testing.T) {
	uci := "wireless.tollgate_2g_open='wifi-iface'\nwireless.tollgate_2g_open.mode='ap'\nwireless.tollgate_2g_open.network='lan'\nwireless.tollgate_2g_open.ssid='old'\n" +
		"wireless.tollgate_5g_open='wifi-iface'\nwireless.tollgate_5g_open.mode='ap'\nwireless.tollgate_5g_open.network='guest'\nwireless.tollgate_5g_open.ssid='old'\n" +
		"wireless.private_radio0='wifi-iface'\nwireless.private_radio0.mode='ap'\nwireless.private_radio0.network='private'\nwireless.private_radio0.ssid='Private-Test'\n"
	var calls [][]string
	c := &Connector{runUCI: func(args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) >= 2 && args[0] == "show" && args[1] == "wireless" {
			return uci, nil
		}
		return "", nil
	}}
	if err := c.ApplyGuestSSID("Explicit-Guest", true); err != nil {
		t.Fatal(err)
	}
	var sets []string
	committed := false
	for _, call := range calls {
		if len(call) >= 2 && call[0] == "set" {
			sets = append(sets, call[1])
			if strings.Contains(call[1], "private_radio0") {
				t.Fatalf("private AP mutated: %v", calls)
			}
		}
		if len(call) >= 2 && call[0] == "commit" && call[1] == "wireless" {
			committed = true
		}
	}
	for _, want := range []string{
		"wireless.tollgate_2g_open.ssid=Explicit-Guest",
		"wireless.tollgate_2g_open.ignore_broadcast_ssid=1",
		"wireless.tollgate_5g_open.ssid=Explicit-Guest",
		"wireless.tollgate_5g_open.ignore_broadcast_ssid=1",
	} {
		found := false
		for _, s := range sets {
			if s == want {
				found = true
			}
		}
		if !found {
			t.Errorf("missing UCI set %q; sets=%v", want, sets)
		}
	}
	if len(sets) != 4 || !committed {
		t.Fatalf("unexpected sets=%v committed=%v", sets, committed)
	}
}

func TestApplyGuestSSIDRefusesEmptyOrNoGuestBeforeWrite(t *testing.T) {
	uci := "wireless.private_radio0='wifi-iface'\nwireless.private_radio0.mode='ap'\nwireless.private_radio0.network='private'\n"
	for _, ssid := range []string{"", "   ", "bad\nssid"} {
		wrote := false
		c := &Connector{runUCI: func(args ...string) (string, error) {
			if len(args) > 0 && args[0] == "set" {
				wrote = true
			}
			return uci, nil
		}}
		if err := c.ApplyGuestSSID(ssid, false); err == nil {
			t.Fatalf("unsafe SSID %q accepted", ssid)
		}
		if wrote {
			t.Fatalf("unsafe SSID %q triggered UCI set", ssid)
		}
	}
}
