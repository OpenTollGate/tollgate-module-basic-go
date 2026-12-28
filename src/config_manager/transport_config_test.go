package config_manager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTransportDefaultsAreSafeAndSchemaBacked(t *testing.T) {
	cfg := NewDefaultConfig()
	if cfg.TransportMode != TransportModeFailover || cfg.FIPSUnderlay != FIPSUnderlayDirect || cfg.FIPSScope != FIPSScopeDisabled || cfg.MeshUnderlay != MeshUnderlayNone {
		t.Fatalf("unsafe transport defaults: %#v", cfg)
	}
	for _, key := range []string{"transport_mode", "fips_underlay", "fips_scope", "mesh_underlay"} {
		if field := findField(GetConfigSchema(), key); field == nil || !field.Editable || len(field.Enum) == 0 {
			t.Fatalf("schema must expose editable enum %q: %#v", key, field)
		}
	}
}

func TestTransportStatusFailsClosedAndDoesNotMutateIntent(t *testing.T) {
	cfg := *NewDefaultConfig()
	cfg.TransportMode = TransportModeMPTCPFIPS
	cfg.FIPSUnderlay = FIPSUnderlayUDPOverBond
	cfg.FIPSScope = FIPSScopeOverlay
	before := cfg
	status := ComputeTransportStatus(cfg, TransportCapabilities{})
	if status.Feasible || status.EffectiveMode != TransportModeFailover || len(status.Reasons) == 0 {
		t.Fatalf("unavailable layered transport must fail closed: %#v", status)
	}
	if !reflect.DeepEqual(cfg, before) {
		t.Fatal("computed transport status must not mutate persisted intent")
	}
	ready := TransportCapabilities{MPTCPReady: true, FIPSServiceReady: true, FIPSInterfaceUp: true, DirectPathReady: true, CarrierReady: true}
	status = ComputeTransportStatus(cfg, ready)
	if !status.Feasible || status.EffectiveMode != TransportModeMPTCPFIPS {
		t.Fatalf("complete capability set must make requested composition feasible: %#v", status)
	}
}

func TestTransportIntentRejectsImpossibleCombinations(t *testing.T) {
	cases := []Config{
		{TransportMode: TransportModeFailover, FIPSUnderlay: FIPSUnderlayUDPOverBond, FIPSScope: FIPSScopeDisabled, MeshUnderlay: MeshUnderlayNone},
		{TransportMode: TransportModeMPTCP, FIPSUnderlay: FIPSUnderlayDirect, FIPSScope: FIPSScopeDisabled, MeshUnderlay: MeshUnderlay80211s},
		{TransportMode: "unknown", FIPSUnderlay: FIPSUnderlayDirect, FIPSScope: FIPSScopeDisabled, MeshUnderlay: MeshUnderlayNone},
	}
	for _, cfg := range cases {
		if err := ValidateTransportIntent(cfg); err == nil {
			t.Fatalf("invalid transport intent accepted: %#v", cfg)
		}
	}
}

func TestTransportDotPathValidation(t *testing.T) {
	cm := &ConfigManager{config: NewDefaultConfig(), ConfigFilePath: filepath.Join(t.TempDir(), "config.json")}
	if err := SaveConfig(cm.ConfigFilePath, cm.config); err != nil {
		t.Fatal(err)
	}
	if err := SetDotPath(cm, "transport_mode", TransportModeMPTCP); err != nil {
		t.Fatalf("set valid mode: %v", err)
	}
	if err := SetDotPath(cm, "transport_mode", "wireguard"); err == nil {
		t.Fatal("invalid transport mode accepted")
	}
}

func TestTransportMigrationPreservesLegacyFieldsAndAddsSafeIntent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"config_version":"v0.0.10","log_level":"debug","metric":"bytes","step_size":7,"accepted_mints":[],"profit_share":[{"factor":1,"identity":"owner"}]}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := EnsureDefaultConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogLevel != "debug" || cfg.StepSize != 7 {
		t.Fatalf("legacy operator fields changed: %#v", cfg)
	}
	if cfg.TransportMode != TransportModeFailover || cfg.FIPSUnderlay != FIPSUnderlayDirect || cfg.FIPSScope != FIPSScopeDisabled || cfg.MeshUnderlay != MeshUnderlayNone {
		t.Fatalf("legacy migration did not install safe intent: %#v", cfg)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"transport_mode", "fips_underlay", "fips_scope", "mesh_underlay"} {
		if _, ok := saved[key]; !ok {
			t.Errorf("migration did not persist %q", key)
		}
	}
}

func TestTransportDefaultsApplyToCurrentVersionConfigMissingFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacyShape := `{"config_version":"v0.0.11","log_level":"debug","metric":"bytes","step_size":7,"accepted_mints":[],"profit_share":[{"factor":1,"identity":"owner"}]}`
	if err := os.WriteFile(path, []byte(legacyShape), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := EnsureDefaultConfig(path)
	if err != nil {
		t.Fatalf("current-version config missing transport fields must load with safe defaults: %v", err)
	}
	if cfg.LogLevel != "debug" || cfg.StepSize != 7 {
		t.Fatalf("operator fields changed: %#v", cfg)
	}
	if cfg.TransportMode != TransportModeFailover || cfg.FIPSUnderlay != FIPSUnderlayDirect || cfg.FIPSScope != FIPSScopeDisabled || cfg.MeshUnderlay != MeshUnderlayNone {
		t.Fatalf("safe transport defaults not applied: %#v", cfg)
	}
}

func TestEnsureDefaultConfigRefusesInvalidTransportWithoutRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	bad := `{"config_version":"v0.0.11","transport_mode":"failover","fips_underlay":"udp_over_bond","fips_scope":"disabled","mesh_underlay":"none","accepted_mints":[],"profit_share":[{"factor":1,"identity":"owner"}]}`
	if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := EnsureDefaultConfig(path)
	if err == nil || !strings.Contains(err.Error(), "udp_over_bond requires") {
		t.Fatalf("expected fail-closed invalid transport error, got %v", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != bad {
		t.Fatal("invalid transport config was rewritten instead of refused")
	}
}

func TestEnsureDefaultConfigPopulatesMissingTransportAtCurrentVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"config_version":"v0.0.11","log_level":"info","metric":"bytes","step_size":22020096,"accepted_mints":[],"profit_share":[{"factor":1,"identity":"owner"}],"wallet":{"backend":"cdk","socket":"/var/run/cdk-walletd.sock"}}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := EnsureDefaultConfig(path)
	if err != nil {
		t.Fatalf("current-version config missing transport fields failed: %v", err)
	}
	if cfg.Wallet.Backend != "cdk" || cfg.TransportMode != TransportModeFailover || cfg.FIPSUnderlay != FIPSUnderlayDirect || cfg.FIPSScope != FIPSScopeDisabled || cfg.MeshUnderlay != MeshUnderlayNone {
		t.Fatalf("unexpected migrated config: %#v", cfg)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["transport_mode"] != "failover" || saved["fips_underlay"] != "direct" || saved["fips_scope"] != "disabled" || saved["mesh_underlay"] != "none" {
		t.Fatalf("migration did not persist safe transport defaults: %s", raw)
	}
}
