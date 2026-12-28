package config_manager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The update channel is one config axis with two selectable values (operator
// decision 2026-12-09). It lives on the main Config struct, NOT on
// InstallConfig: InstallConfig is absent from GetConfigSchema and is not
// covered by TestSchemaCoversAllConfigStructFields, so a value stored there
// would never render in the admin board. ReleaseChannel on InstallConfig is
// dead and is deliberately left alone in this change.

// directSchemaField finds a field by JSON key among these siblings only. It is
// deliberately distinct from schemaFieldByPath (field_capabilities_test.go),
// which walks the whole tree from the root: this test needs to prove that
// `channel` is a DIRECT child of `update`, not merely somewhere nested under
// a path that happens to end in ".channel".
func directSchemaField(schema []FieldSchema, key string) *FieldSchema {
	for i := range schema {
		if schema[i].JSONKey == key {
			return &schema[i]
		}
	}
	return nil
}

func TestUpdateChannelFieldExistsInSchema(t *testing.T) {
	update := directSchemaField(GetConfigSchema(), "update")
	if update == nil {
		t.Fatal("schema has no `update` object; the board's schema-form cannot render the channel selector")
	}
	if update.Type != "object" {
		t.Fatalf("update.Type = %q, want object", update.Type)
	}
	channel := directSchemaField(update.Children, "channel")
	if channel == nil {
		t.Fatal("schema has no `update.channel` child")
	}
	if channel.Type != "string" {
		t.Fatalf("update.channel type = %q, want string", channel.Type)
	}
	want := []string{"stable", "alpha"}
	if len(channel.Enum) != len(want) {
		t.Fatalf("update.channel enum = %v, want %v", channel.Enum, want)
	}
	for i, v := range want {
		if channel.Enum[i] != v {
			t.Fatalf("update.channel enum[%d] = %q, want %q", i, channel.Enum[i], v)
		}
	}
	if !channel.Editable {
		t.Fatal("update.channel must be editable; the operator switches channels in settings")
	}
	if channel.Default != "stable" {
		t.Fatalf("update.channel default = %v, want stable", channel.Default)
	}
	if channel.Description == "" {
		t.Fatal("update.channel must carry a description (TestSchemaEditableFieldsHaveDescriptions)")
	}
}

// The field must be on the MAIN Config so the schema drift test covers it and
// the board renders it. A value on InstallConfig never renders.
func TestUpdateChannelIsOnTheMainConfigNotInstallConfig(t *testing.T) {
	cfg := NewDefaultConfig()
	if cfg.Update.Channel != "stable" {
		t.Fatalf("NewDefaultConfig().Update.Channel = %q, want stable", cfg.Update.Channel)
	}

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal default config: %v", err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal default config: %v", err)
	}
	update, ok := decoded["update"].(map[string]interface{})
	if !ok {
		t.Fatalf("marshalled default config has no `update` object: %s", string(raw))
	}
	if update["channel"] != "stable" {
		t.Fatalf("marshalled update.channel = %v, want stable", update["channel"])
	}
}

// An existing config written before the field existed decodes it as the empty
// string, which MUST mean stable rather than "unknown channel". The accessor is
// where that rule lives so no caller has to remember it.
func TestUpdateChannelAccessorTreatsEmptyAsStable(t *testing.T) {
	cases := map[string]string{
		"":       "stable",
		"stable": "stable",
		"alpha":  "alpha",
		"ALPHA":  "alpha",
		" alpha": "alpha",
	}
	for in, want := range cases {
		c := &Config{}
		c.Update.Channel = in
		if got := c.UpdateChannel(); got != want {
			t.Fatalf("UpdateChannel() with %q = %q, want %q", in, got, want)
		}
	}
}

// An unrecognised value must not be silently coerced into a channel: the
// checker has to report it so the operator sees a misconfiguration instead of
// a checker quietly following a channel nobody selected.
func TestUpdateChannelAccessorPassesThroughUnknownValues(t *testing.T) {
	c := &Config{}
	c.Update.Channel = "nightly"
	if got := c.UpdateChannel(); got != "nightly" {
		t.Fatalf("UpdateChannel() = %q, want the raw value so the caller reports an error", got)
	}
}

// A config that predates the field must load and keep serving: the empty value
// is legal, and reading it yields stable.
func TestLegacyConfigWithoutUpdateSectionLoads(t *testing.T) {
	var cfg Config
	legacy := []byte(`{"config_version":"v0.0.11","log_level":"info","step_size":22020096}`)
	if err := json.Unmarshal(legacy, &cfg); err != nil {
		t.Fatalf("a config without an update section must load: %v", err)
	}
	if got := cfg.UpdateChannel(); got != "stable" {
		t.Fatalf("legacy config channel = %q, want stable", got)
	}
}

// The dot-path setter must accept the new key (the board writes settings
// through config_set, which validates against the schema) and refuse a value
// outside the enum.
func TestSetDotPathAcceptsUpdateChannel(t *testing.T) {
	cm := newUpdateTestConfigManager(t)
	if err := SetDotPath(cm, "update.channel", "alpha"); err != nil {
		t.Fatalf("set update.channel=alpha: %v", err)
	}
	if got := cm.GetConfig().UpdateChannel(); got != "alpha" {
		t.Fatalf("after set, channel = %q, want alpha", got)
	}
	if err := SetDotPath(cm, "update.channel", "beta"); err == nil {
		t.Fatal("setting an out-of-enum value must be refused by the schema")
	}
	if got := cm.GetConfig().UpdateChannel(); got != "alpha" {
		t.Fatalf("a refused set must not change the stored value, got %q", got)
	}
}

// The value must survive a save/load round trip: it is operator state.
func TestUpdateChannelSurvivesReload(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	installPath := filepath.Join(dir, "install.json")
	identPath := filepath.Join(dir, "identities.json")
	cm, err := NewConfigManager(cfgPath, installPath, identPath)
	if err != nil {
		t.Fatalf("manager: %v", err)
	}
	if err := SetDotPath(cm, "update.channel", "alpha"); err != nil {
		t.Fatalf("set: %v", err)
	}

	reloaded, err := NewConfigManager(cfgPath, installPath, identPath)
	if err != nil {
		t.Fatalf("reload manager: %v", err)
	}
	if got := reloaded.GetConfig().UpdateChannel(); got != "alpha" {
		t.Fatalf("after reload, channel = %q, want alpha", got)
	}
}

// The accessor is a method on Config; assert its receiver shape stays on the
// main Config so the schema drift test covers it.
func TestUpdateChannelAccessorIsOnTheMainConfig(t *testing.T) {
	var _ func() string = (&Config{}).UpdateChannel
	if strings.TrimSpace(NewDefaultConfig().UpdateChannel()) == "" {
		t.Fatal("the default config must resolve to a channel, not an empty string")
	}
}

// newUpdateTestConfigManager builds a ConfigManager over a temp dir so no test
// in this file can touch /etc/tollgate.
func newUpdateTestConfigManager(t *testing.T) *ConfigManager {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	installPath := filepath.Join(dir, "install.json")
	identPath := filepath.Join(dir, "identities.json")
	if err := os.WriteFile(identPath, []byte(`{"config_version":"v0.0.1","owned_identities":[],"public_identities":[]}`), 0o600); err != nil {
		t.Fatalf("seed identities: %v", err)
	}
	cm, err := NewConfigManager(cfgPath, installPath, identPath)
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}
	return cm
}
