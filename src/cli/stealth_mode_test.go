package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

const wirelessFixtureCredential = "fixture-not-a-real-credential"

func seedGuestWireless(t *testing.T) (state, log string) {
	state, log = fakeUCI(t)
	seedState(t, state,
		"wireless.radio0=wifi-device",
		"wireless.radio1=wifi-device",
		"wireless.tollgate_2g_open=wifi-iface",
		"wireless.tollgate_2g_open.mode=ap",
		"wireless.tollgate_2g_open.network=lan",
		"wireless.tollgate_2g_open.ssid=!TollGate-OQ3Q",
		"wireless.default_radio1=wifi-iface",
		"wireless.default_radio1.mode=ap",
		"wireless.default_radio1.network=lan",
		"wireless.default_radio1.name=tollgate_5g_open",
		"wireless.tollgate=wifi-iface",
		"wireless.tollgate.mode=ap",
		"wireless.tollgate.network=tollgate",
		"wireless.private_radio0=wifi-iface",
		"wireless.private_radio0.mode=ap",
		"wireless.private_radio0.network=private",
		"wireless.private_radio0.hidden=0",
		"wireless.private_radio0.key="+wirelessFixtureCredential,
		"wireless.private_radio1=wifi-iface",
		"wireless.private_radio1.mode=ap",
		"wireless.private_radio1.network=private",
		"wireless.tollgate_sta_2g=wifi-iface",
		"wireless.tollgate_sta_2g.mode=sta",
		"wireless.tollgate_sta_2g.name=tollgate_2g_open",
	)
	return state, log
}

func TestStealthModeSchema(t *testing.T) {
	var field *config_manager.FieldSchema
	schema := config_manager.GetConfigSchema()
	for i := range schema {
		f := &schema[i]
		if f.JSONKey == "stealth_mode" {
			field = f
			break
		}
	}
	if field == nil {
		t.Fatal("config schema must expose stealth_mode so the CLI and admin board can toggle it")
	}
	if field.Type != "bool" || !field.Editable {
		t.Errorf("stealth_mode must be an editable bool, got type=%q editable=%v", field.Type, field.Editable)
	}
	if field.Default != false || field.Required {
		t.Errorf("stealth_mode must default to false and be optional, got default=%v required=%v", field.Default, field.Required)
	}
	if field.Secret {
		t.Error("stealth_mode is not a secret: the operator needs to read it")
	}
	low := strings.ToLower(field.Description)
	if !strings.Contains(low, "obfuscat") || !strings.Contains(low, "not security") {
		t.Errorf("description must state that a hidden SSID is obfuscation, not security: %q", field.Description)
	}
	raw, err := json.Marshal(config_manager.NewDefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"stealth_mode":false`) {
		t.Errorf("default config must serialize stealth_mode=false, got %s", raw)
	}
}

func TestApplyStealthModeHidesOnlyGuestAPs(t *testing.T) {
	_, log := seedGuestWireless(t)
	cfg := config_manager.NewDefaultConfig()
	cfg.StealthMode = true

	results := applyStealthMode(cfg)
	if len(results) != 1 || results[0].Status != statusApplied {
		t.Fatalf("enabling stealth mode must apply, got %+v", results)
	}
	got := uciLog(t, log)
	for _, want := range []string{
		"set wireless.tollgate_2g_open.hidden=1",
		"set wireless.default_radio1.hidden=1",
		"set wireless.tollgate.hidden=1",
		"commit wireless",
		"wifi reload",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("uci log missing %q\nlog:\n%s", want, got)
		}
	}
	for _, forbidden := range []string{
		"wireless.private_radio0.hidden",
		"wireless.private_radio1.hidden",
		"wireless.tollgate_sta_2g.hidden",
	} {
		if strings.Contains(got, forbidden) {
			t.Errorf("stealth mode must not touch %s\nlog:\n%s", forbidden, got)
		}
	}
	if strings.Contains(got, wirelessFixtureCredential) {
		t.Error("stealth apply must never echo the private network passphrase")
	}
}

func TestApplyStealthModeDefaultVisibleWritesNothing(t *testing.T) {
	_, log := seedGuestWireless(t)
	results := applyStealthMode(config_manager.NewDefaultConfig())
	if len(results) != 1 || results[0].Status != statusUnchanged {
		t.Fatalf("default stealth_mode=false must be a no-op on a visible router, got %+v", results)
	}
	got := uciLog(t, log)
	if strings.Contains(got, "uci set") || strings.Contains(got, "wifi reload") {
		t.Errorf("default stealth_mode=false must not write UCI or reload wifi:\n%s", got)
	}
}

func TestApplyStealthModeDisableRestoresVisibility(t *testing.T) {
	state, log := seedGuestWireless(t)
	seedState(t, state,
		"wireless.radio0=wifi-device",
		"wireless.tollgate_2g_open=wifi-iface",
		"wireless.tollgate_2g_open.mode=ap",
		"wireless.tollgate_2g_open.hidden=1",
		"wireless.private_radio0=wifi-iface",
		"wireless.private_radio0.mode=ap",
		"wireless.private_radio0.network=private",
		"wireless.private_radio0.hidden=1",
	)
	cfg := config_manager.NewDefaultConfig()
	cfg.StealthMode = false
	results := applyStealthMode(cfg)
	if len(results) != 1 || results[0].Status != statusApplied {
		t.Fatalf("disabling stealth mode must restore visibility, got %+v", results)
	}
	got := uciLog(t, log)
	if !strings.Contains(got, "set wireless.tollgate_2g_open.hidden=0") {
		t.Errorf("guest AP must be made visible again\n%s", got)
	}
	if strings.Contains(got, "wireless.private_radio0.hidden") {
		t.Errorf("private AP must stay untouched even when hidden\n%s", got)
	}
}

func TestApplyStealthModeIsIdempotent(t *testing.T) {
	_, log := seedGuestWireless(t)
	cfg := config_manager.NewDefaultConfig()
	cfg.StealthMode = true
	if r := applyStealthMode(cfg); r[0].Status != statusApplied {
		t.Fatalf("seed enable failed: %+v", r)
	}
	// fakeUCI persists set values into state, so the second apply sees hidden=1.
	first := uciLog(t, log)
	results := applyStealthMode(cfg)
	if results[0].Status != statusUnchanged {
		t.Fatalf("second apply must be unchanged, got %+v", results)
	}
	second := uciLog(t, log)
	added := strings.TrimPrefix(second, first)
	if strings.Contains(added, "uci set") || strings.Contains(added, "wifi reload") {
		t.Errorf("an idempotent apply must not write or reload:\n%s", added)
	}
}

func TestHandleConfigSetStealthModeAppliesImmediately(t *testing.T) {
	_, log := seedGuestWireless(t)
	s := newConfigCLIServer(t)

	resp := s.handleConfigSet("stealth_mode", "true")
	if !resp.Success {
		t.Fatalf("config set stealth_mode true failed: %s", resp.Error)
	}
	got := uciLog(t, log)
	if !strings.Contains(got, "set wireless.tollgate_2g_open.hidden=1") ||
		!strings.Contains(got, "wifi reload") {
		t.Errorf("config set must converge stealth mode immediately:\n%s", got)
	}
	if cfg := s.configManager.GetConfig(); !cfg.StealthMode {
		t.Fatal("config must persist stealth_mode=true")
	}
	get := s.handleConfigGet()
	if get.Success == false {
		t.Fatalf("config get failed: %s", get.Error)
	}
	encoded, _ := json.Marshal(get.Data)
	if !strings.Contains(string(encoded), `"stealth_mode":true`) {
		t.Errorf("config get must expose stealth_mode:true, got %s", encoded)
	}

	resp = s.handleConfigSet("stealth_mode", "false")
	if !resp.Success {
		t.Fatalf("config set stealth_mode false failed: %s", resp.Error)
	}
	got = uciLog(t, log)
	if !strings.Contains(got, "set wireless.tollgate_2g_open.hidden=0") {
		t.Errorf("config set stealth_mode false must make the SSID visible again:\n%s", got)
	}
}
