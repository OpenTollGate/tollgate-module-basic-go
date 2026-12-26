package wireless_gateway_manager

import (
	"sort"
	"strings"
	"testing"
)

type fakeGuestRouter struct {
	uci           map[string]string
	calls         []string
	statusByIface map[string]string
}

func (f *fakeGuestRouter) runUCI(args ...string) (string, error) {
	f.calls = append(f.calls, "uci "+strings.Join(args, " "))
	if len(args) == 0 {
		return "", nil
	}
	switch args[0] {
	case "show":
		var b strings.Builder
		keys := make([]string, 0, len(f.uci))
		for k := range f.uci {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(k + "='" + f.uci[k] + "'\n")
		}
		return b.String(), nil
	case "get":
		if v, ok := f.uci[args[1]]; ok {
			return v + "\n", nil
		}
		return "", errFake("uci: Entry not found")
	case "set":
		kv := strings.SplitN(args[1], "=", 2)
		if len(kv) == 2 {
			f.uci[kv[0]] = kv[1]
		}
		return "", nil
	default:
		return "", nil
	}
}

func (f *fakeGuestRouter) runUbus(args ...string) (string, error) {
	f.calls = append(f.calls, "ubus "+strings.Join(args, " "))
	if len(args) > 0 && args[0] == "list" {
		return "hostapd.phy0-ap0\nhostapd.phy0-ap1\nhostapd.phy1-ap0\nnetwork.interface\n", nil
	}
	if len(args) >= 3 && args[0] == "call" && args[2] == "get_status" {
		if out, ok := f.statusByIface[args[1]]; ok {
			return out, nil
		}
	}
	return "", nil
}

func seedGuestRouter() *fakeGuestRouter {
	return &fakeGuestRouter{uci: map[string]string{
		"wireless.tollgate_2g_open":                 "wifi-iface",
		"wireless.tollgate_2g_open.mode":            "ap",
		"wireless.tollgate_2g_open.network":         "tollgate",
		"wireless.tollgate_2g_open.name":            "tollgate_2g_open",
		"wireless.tollgate_2g_open.ssid":            "!TollGate-OQ3Q",
		"wireless.tollgate_2g_open.hidden":          "1",
		"wireless.tollgate_2g_open.ifname":          "phy0-ap1",
		"wireless.tollgate_2g_open.vendor_elements": "dd0a0050f204104a00011040dd06212121010101",
		"wireless.private_radio0":                   "wifi-iface",
		"wireless.private_radio0.mode":              "ap",
		"wireless.private_radio0.network":           "private",
		"wireless.private_radio0.ifname":            "phy0-ap0",
		"wireless.private_radio0.ssid":              "Private-c08r4d0r-OQ3Q",
		"wireless.private_radio0.vendor_elements":   "dd0a0050f204104a00011040",
	}}
}

func TestEmitVendorIEGuestOnlyPersistsAndPreservesForeign(t *testing.T) {
	f := seedGuestRouter()
	conn := &Connector{runUCI: f.runUCI, runUbus: f.runUbus}
	p := NewVendorElementProcessor(conn, true)
	adv := TollGateAdvertisement{Version: 1, HasInternet: true, MintURL: "https://mint.example", PricePerStep: 7, StepSize: 1000}
	if err := EmitTollGateVendorIE(p, adv); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(f.calls, "\n")
	if strings.Contains(joined, "hostapd.phy0-ap0") {
		t.Errorf("private AP hostapd interface was written:\n%s", joined)
	}
	if !strings.Contains(joined, "ubus call hostapd.phy0-ap1 set_vendor_elements") {
		t.Errorf("guest hidden AP did not receive set_vendor_elements:\n%s", joined)
	}
	if !strings.Contains(joined, "ubus call hostapd.phy0-ap1 update_beacon") {
		t.Errorf("guest hidden AP did not rebuild its beacon after set_vendor_elements:\n%s", joined)
	}
	if strings.Contains(joined, "hostapd.phy0-ap0 update_beacon") {
		t.Errorf("private AP beacon was updated:\n%s", joined)
	}
	if strings.Contains(joined, "wireless.private_radio0.vendor_elements=") {
		t.Errorf("private AP UCI vendor_elements was written:\n%s", joined)
	}
	got := f.uci["wireless.tollgate_2g_open.vendor_elements"]
	if !strings.Contains(got, "dd0a0050f204104a00011040") {
		t.Errorf("foreign element dropped from persisted value: %s", got)
	}
	if strings.Count(got, "dd") < 2 || !strings.Contains(got, tollgateOUI+"01") {
		t.Errorf("tollgate element missing from persisted value: %s", got)
	}
	if strings.Count(got, tollgateOUI) != 1 {
		t.Errorf("old tollgate IE was not replaced, got %s", got)
	}
	if !strings.Contains(joined, "uci commit wireless") {
		t.Errorf("vendor_elements not committed:\n%s", joined)
	}

	// Second emit must remain idempotent: exactly one TollGate IE.
	f.calls = nil
	if err := EmitTollGateVendorIE(p, adv); err != nil {
		t.Fatal(err)
	}
	got2 := f.uci["wireless.tollgate_2g_open.vendor_elements"]
	if got2 != got {
		t.Errorf("emit not idempotent:\nfirst  %s\nsecond %s", got, got2)
	}
}

func TestEmitVendorIEGuestSharedSSIDPersistsBothRadios(t *testing.T) {
	// OpenWrt often does not persist ifname; both guest APs share the SSID.
	f := &fakeGuestRouter{
		uci: map[string]string{
			"wireless.default_radio0":         "wifi-iface",
			"wireless.default_radio0.mode":    "ap",
			"wireless.default_radio0.network": "lan",
			"wireless.default_radio0.name":    "tollgate_2g_open",
			"wireless.default_radio0.device":  "radio0",
			"wireless.default_radio0.ssid":    "WLAN-PRTA",
			"wireless.default_radio0.hidden":  "1",
			"wireless.default_radio1":         "wifi-iface",
			"wireless.default_radio1.mode":    "ap",
			"wireless.default_radio1.network": "lan",
			"wireless.default_radio1.name":    "tollgate_5g_open",
			"wireless.default_radio1.device":  "radio1",
			"wireless.default_radio1.ssid":    "WLAN-PRTA",
			"wireless.default_radio1.hidden":  "1",
			"wireless.private_radio0":         "wifi-iface",
			"wireless.private_radio0.mode":    "ap",
			"wireless.private_radio0.network": "private",
			"wireless.private_radio0.ssid":    "Private-test",
		},
		statusByIface: map[string]string{
			"hostapd.phy0-ap0": `{"ssid":"WLAN-PRTA","phy":"phy0"}`,
			"hostapd.phy1-ap0": `{"ssid":"WLAN-PRTA","phy":"phy1"}`,
			"hostapd.phy0-ap1": `{"ssid":"Private-test","phy":"phy0"}`,
		},
	}
	conn := &Connector{runUCI: f.runUCI, runUbus: f.runUbus}
	p := NewVendorElementProcessor(conn, true)
	if err := EmitTollGateVendorIE(p, TollGateAdvertisement{Version: 1, PricePerStep: 1, StepSize: 60000}); err != nil {
		t.Fatal(err)
	}
	for _, sec := range []string{"wireless.default_radio0.vendor_elements", "wireless.default_radio1.vendor_elements"} {
		if !strings.Contains(f.uci[sec], tollgateOUI+"01") {
			t.Errorf("%s not persisted: %q", sec, f.uci[sec])
		}
	}
	if got := f.uci["wireless.private_radio0.vendor_elements"]; got != "" {
		t.Errorf("private AP vendor_elements written: %q", got)
	}
	joined := strings.Join(f.calls, "\n")
	if strings.Contains(joined, "hostapd.phy0-ap1 set_vendor_elements") {
		t.Errorf("private AP interface written:\n%s", joined)
	}
	for _, iface := range []string{"hostapd.phy0-ap0", "hostapd.phy1-ap0"} {
		if !strings.Contains(joined, "ubus call "+iface+" set_vendor_elements") {
			t.Errorf("guest interface %s not written:\n%s", iface, joined)
		}
		if !strings.Contains(joined, "ubus call "+iface+" update_beacon") {
			t.Errorf("guest interface %s did not rebuild its beacon:\n%s", iface, joined)
		}
	}
}

func TestEmitVendorIEGatedOffWritesNothing(t *testing.T) {
	f := seedGuestRouter()
	conn := &Connector{runUCI: f.runUCI, runUbus: f.runUbus}
	p := NewVendorElementProcessor(conn, false)
	if err := EmitTollGateVendorIE(p, TollGateAdvertisement{Version: 1}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("disabled emitter made calls: %v", f.calls)
	}
}

func TestAdvertisementFromSignedEvent(t *testing.T) {
	raw := []byte(`{"kind":10021,"pubkey":"aabbcc","tags":[["metric","bytes"],["step_size","60000"],["price_per_step","cashu","7","sat","https://mint.example","1"]]}`)
	adv, err := AdvertisementFromSignedEvent(raw)
	if err != nil {
		t.Fatal(err)
	}
	if adv.PricePerStep != 7 || adv.StepSize != 60000 || adv.MintURL != "https://mint.example" || string(adv.Pubkey) != "\xaa\xbb\xcc" {
		t.Fatalf("advert = %+v", adv)
	}
	if _, err := AdvertisementFromSignedEvent([]byte(`{"kind":1}`)); err == nil {
		t.Fatal("wrong kind accepted")
	}
}

func TestStripTollGateVendorIE(t *testing.T) {
	in := "dd0a0050f204104a00011040dd06212121010101"
	got, err := stripTollGateVendorIE(in)
	if err != nil {
		t.Fatal(err)
	}
	if got != "dd0a0050f204104a00011040" {
		t.Fatalf("strip = %q", got)
	}
	if _, err := stripTollGateVendorIE("zz"); err == nil {
		t.Fatal("invalid hex accepted")
	}
}
