package cli

import (
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/stealthssid"
)

func seedGuestSSIDState(t *testing.T) (state, log string) {
	state, log = fakeUCI(t)
	seedState(t, state,
		"tollgate.device.code=OQ3Q",
		"tollgate.device.nym=c08r4d0r",
		"wireless.radio0=wifi-device",
		"wireless.radio1=wifi-device",
		"wireless.tollgate_2g_open=wifi-iface",
		"wireless.tollgate_2g_open.mode=ap",
		"wireless.tollgate_2g_open.network=tollgate",
		"wireless.tollgate_2g_open.name=tollgate_2g_open",
		"wireless.tollgate_2g_open.ssid=!TollGate-OQ3Q",
		"wireless.default_radio1=wifi-iface",
		"wireless.default_radio1.mode=ap",
		"wireless.default_radio1.network=lan",
		"wireless.default_radio1.name=tollgate_5g_open",
		"wireless.default_radio1.ssid=!TollGate-OQ3Q",
		"wireless.tollgate=wifi-iface",
		"wireless.tollgate.mode=ap",
		"wireless.tollgate.network=tollgate",
		"wireless.tollgate.ssid=!TollGate-OQ3Q",
		"wireless.private_radio0=wifi-iface",
		"wireless.private_radio0.mode=ap",
		"wireless.private_radio0.network=private",
		"wireless.private_radio0.ssid=Private-c08r4d0r-OQ3Q",
		"wireless.private_radio1=wifi-iface",
		"wireless.private_radio1.mode=ap",
		"wireless.private_radio1.network=private",
		"wireless.private_radio1.ssid=Private-c08r4d0r-OQ3Q",
		"nodogsplash.@nodogsplash[0].gatewayname=!TollGate-OQ3Q Portal",
	)
	return state, log
}

func TestGuestSSIDExplicitSelectionAppliesOnlyToGuestAPs(t *testing.T) {
	state, log := seedGuestSSIDState(t)
	cfg := config_manager.NewDefaultConfig()
	cfg.StealthSSIDMode = "blend"
	cfg.GuestSSID = "WLAN-7F3A"

	results := applySSIDNames(cfg)
	found := false
	for _, r := range results {
		if r.Setting == "captive_ssid" && r.Status == statusApplied {
			found = true
		}
	}
	if !found {
		t.Fatalf("captive_ssid not applied: %+v", results)
	}
	got := uciLog(t, log)
	for _, want := range []string{
		"set wireless.tollgate_2g_open.ssid=WLAN-7F3A",
		"set wireless.default_radio1.ssid=WLAN-7F3A",
		"set wireless.tollgate.ssid=WLAN-7F3A",
		"set nodogsplash.@nodogsplash[0].gatewayname=WLAN-7F3A Portal",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("uci log missing %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "wireless.private_radio0.ssid=") {
		t.Errorf("custom guest SSID touched private AP:\n%s", got)
	}
	_ = state
	if got, _ := getUCIValue("wireless.private_radio0.ssid"); got != "Private-c08r4d0r-OQ3Q" {
		t.Errorf("private SSID changed: %q", got)
	}
}

func TestGuestSSIDRefusesBrandPrivateAndNeighbourShape(t *testing.T) {
	_, _ = seedGuestSSIDState(t)
	for _, bad := range []string{"TollGate-1234", "!Archipelago-1234", "Private-c08r4d0r-OQ3Q", "Private-other", strings.Repeat("x", 33)} {
		cfg := config_manager.NewDefaultConfig()
		cfg.StealthSSIDMode = "custom"
		cfg.GuestSSID = bad
		results := applySSIDNames(cfg)
		refused := false
		for _, r := range results {
			if r.Setting == "guest_ssid" && r.Status == statusRefused {
				refused = true
			}
		}
		if !refused {
			t.Errorf("guest_ssid %q was not refused: %+v", bad, results)
		}
	}
}

func TestBlendModeWithoutGuestSSIDWritesNothing(t *testing.T) {
	_, log := seedGuestSSIDState(t)
	cfg := config_manager.NewDefaultConfig()
	cfg.StealthSSIDMode = "blend"
	results := applySSIDNames(cfg)
	for _, r := range results {
		if r.Setting == "guest_ssid" {
			t.Errorf("blend mode without explicit guest_ssid produced guest_ssid result: %+v", r)
		}
	}
	if strings.Contains(uciLog(t, log), "set wireless.tollgate_2g_open.ssid=") {
		t.Errorf("suggestion-only blend mode wrote guest SSID:\n%s", uciLog(t, log))
	}
}

func TestStealthSuggestNeverWritesAndApplyIsExplicit(t *testing.T) {
	_, log := seedGuestSSIDState(t)
	s := newConfigCLIServer(t)
	resp := s.handleStealthNetworkCommand([]string{"suggest", "3"})
	if !resp.Success {
		t.Fatalf("suggest failed: %s", resp.Error)
	}
	before := uciLog(t, log)
	if strings.Contains(before, "uci set") || strings.Contains(before, "wifi reload") {
		t.Fatalf("suggest wrote router state:\n%s", before)
	}
	data, _ := resp.Data.(map[string]interface{})
	suggestions, _ := data["suggestions"].([]stealthssid.Suggestion)
	if len(suggestions) != 3 {
		t.Fatalf("suggestions = %#v", data["suggestions"])
	}
	first := suggestions[0]
	apply := s.handleStealthNetworkCommand([]string{"apply", first.SSID})
	if !apply.Success {
		t.Fatalf("apply failed: %s", apply.Error)
	}
	if !strings.Contains(uciLog(t, log), "set wireless.tollgate_2g_open.ssid="+first.SSID) {
		t.Errorf("explicit apply did not write selected SSID:\n%s", uciLog(t, log))
	}
	// Brand name is refused before touching config.
	if bad := s.handleStealthNetworkCommand([]string{"apply", "TollGate-BAD"}); bad.Success {
		t.Fatalf("bad apply succeeded: %+v", bad)
	}
}
