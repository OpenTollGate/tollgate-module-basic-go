package wireless_gateway_manager

import (
	"strings"
	"testing"
)

func TestSetLocalAPVendorElementsOnlyTargetsGuestAP(t *testing.T) {
	var calls [][]string
	runUbus := func(args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) > 0 && args[0] == "list" {
			return "hostapd.phy0-ap0\nhostapd.phy0-ap1\n", nil
		}
		return "", nil
	}
	c := &Connector{runUbus: runUbus}
	c.runUCI = func(args ...string) (string, error) {
		return testGuestWirelessUCI +
			"wireless.private_radio0='wifi-iface'\n" +
			"wireless.private_radio0.mode='ap'\n" +
			"wireless.private_radio0.network='private'\n" +
			"wireless.private_radio0.ssid='Private-Test'\n" +
			"wireless.private_radio0.ifname='phy0-ap1'\n", nil
	}
	p := &VendorElementProcessor{connector: c}
	if err := p.SetLocalAPVendorElements(map[string]string{"tollgate": "dd06212121"}); err != nil {
		t.Fatal(err)
	}
	var mutated []string
	for _, call := range calls {
		if len(call) >= 3 && call[2] == "set_vendor_elements" {
			mutated = append(mutated, call[1])
		}
	}
	if len(mutated) != 1 || mutated[0] != "hostapd.phy0-ap0" {
		t.Fatalf("guest-only mutation failed: mutated=%v calls=%v", mutated, calls)
	}
}

func TestSetLocalAPVendorElementsFailsClosedWithoutGuestPolicy(t *testing.T) {
	var calls [][]string
	c := &Connector{runUbus: func(args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) > 0 && args[0] == "list" {
			return "hostapd.phy0-ap0\nhostapd.phy0-ap1\n", nil
		}
		return "", nil
	}}
	c.runUCI = func(args ...string) (string, error) {
		return "wireless.private_radio0='wifi-iface'\n" +
			"wireless.private_radio0.mode='ap'\n" +
			"wireless.private_radio0.network='private'\n" +
			"wireless.private_radio0.ifname='phy0-ap1'\n", nil
	}
	p := &VendorElementProcessor{connector: c}
	if err := p.SetLocalAPVendorElements(map[string]string{"tollgate": "dd06212121"}); err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call) >= 3 && call[2] == "set_vendor_elements" {
			t.Fatalf("wrote without a guest AP policy: %v", call)
		}
	}
}

func TestSetLocalAPVendorElementsMatchesGuestByHostapdStatusSSID(t *testing.T) {
	var mutated []string
	c := &Connector{runUbus: func(args ...string) (string, error) {
		if len(args) > 0 && args[0] == "list" {
			return "hostapd.phy0-ap0\nhostapd.phy0-ap1\n", nil
		}
		if len(args) >= 3 && args[2] == "get_status" {
			if args[1] == "hostapd.phy0-ap0" {
				return `{"ssid":"!TollGate-TEST"}`, nil
			}
			return `{"ssid":"Private-Test"}`, nil
		}
		if len(args) >= 3 && args[2] == "set_vendor_elements" {
			mutated = append(mutated, args[1])
		}
		return "", nil
	}}
	c.runUCI = func(args ...string) (string, error) {
		// Guest section intentionally has no ifname: resolve via hostapd status.
		return "wireless.tollgate_2g_open='wifi-iface'\n" +
			"wireless.tollgate_2g_open.mode='ap'\n" +
			"wireless.tollgate_2g_open.network='lan'\n" +
			"wireless.tollgate_2g_open.ssid='!TollGate-TEST'\n" +
			"wireless.private_radio0='wifi-iface'\n" +
			"wireless.private_radio0.mode='ap'\n" +
			"wireless.private_radio0.network='private'\n" +
			"wireless.private_radio0.ssid='Private-Test'\n" +
			"wireless.private_radio0.ifname='phy0-ap1'\n", nil
	}
	p := &VendorElementProcessor{connector: c}
	if err := p.SetLocalAPVendorElements(map[string]string{"tollgate": "dd06212121"}); err != nil {
		t.Fatal(err)
	}
	if len(mutated) != 1 || mutated[0] != "hostapd.phy0-ap0" {
		t.Fatalf("SSID-matched guest mutation wrong: %v", mutated)
	}
}

func TestPrivateVendorElementsAreNotCopiedToGuestPayload(t *testing.T) {
	const privateElement = "dd0e0050f204104a0001101040"
	f := &fakeUbus{listOut: "hostapd.phy0-ap0\n"}
	c := &Connector{runUbus: f.run}
	c.runUCI = func(args ...string) (string, error) {
		return testGuestWirelessUCI +
			"wireless.private_radio0='wifi-iface'\n" +
			"wireless.private_radio0.mode='ap'\n" +
			"wireless.private_radio0.network='private'\n" +
			"wireless.private_radio0.vendor_elements='" + privateElement + "'\n", nil
	}
	p := &VendorElementProcessor{connector: c}
	if err := p.SetLocalAPVendorElements(map[string]string{"tollgate": "dd06212121"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.setCall(), privateElement) {
		t.Fatalf("private AP vendor element leaked into guest payload: %s", f.setCall())
	}
}
