package config_manager

import "testing"

func findRadiusSchemaField(t *testing.T) FieldSchema {
	t.Helper()
	for _, f := range GetConfigSchema() {
		if f.JSONKey == "radius" {
			return f
		}
	}
	t.Fatal("radius schema field not found")
	return FieldSchema{}
}

func radiusChild(t *testing.T, fields []FieldSchema, key string) FieldSchema {
	t.Helper()
	for _, f := range fields {
		if f.JSONKey == key {
			return f
		}
	}
	t.Fatalf("radius schema child %q not found", key)
	return FieldSchema{}
}

func TestRadiusSchemaContract(t *testing.T) {
	radius := findRadiusSchemaField(t)
	if radius.Type != "object" || !radius.Editable || radius.Required {
		t.Fatalf("radius field shape = %+v", radius)
	}

	enabled := radiusChild(t, radius.Children, "enabled")
	if enabled.Default != false {
		t.Fatalf("enabled default = %v, want false (opt-in)", enabled.Default)
	}
	// Enabling the responder opens a grant-producing listener; it carries
	// the same explicit-confirmation requirement as mining.enabled.
	if !enabled.ConfirmationRequired {
		t.Fatal("enabled must require operator confirmation")
	}

	listen := radiusChild(t, radius.Children, "listen")
	if listen.Default != "127.0.0.1:1812" {
		t.Fatalf("listen default = %v, want loopback 127.0.0.1:1812 (decision D5)", listen.Default)
	}

	secrets := radiusChild(t, radius.Children, "secrets_file")
	if secrets.Default != "" || secrets.Secret {
		t.Fatalf("secrets_file schema = %+v (path is public; the secrets are in the file)", secrets)
	}

	mode := radiusChild(t, radius.Children, "mode")
	if mode.Default != "pap" || len(mode.Enum) != 1 || mode.Enum[0] != "pap" {
		t.Fatalf("mode schema = %+v (pap must be the only selectable mode)", mode)
	}

	unit := radiusChild(t, radius.Children, "session_unit")
	if unit.Default != "time" || len(unit.Enum) != 1 || unit.Enum[0] != "time" {
		t.Fatalf("session_unit schema = %+v (time must be the only selectable unit)", unit)
	}

	// Capability annotations: publicly readable, restart-applied (there is
	// no live hook), and nothing in this block is a secret value.
	for _, child := range radius.Children {
		if child.ReadTier != ReadTierPublic {
			t.Fatalf("%s read_tier = %q, want public", child.JSONKey, child.ReadTier)
		}
		if child.RuntimeApply != RuntimeApplyRestart {
			t.Fatalf("%s runtime_apply = %q, want restart", child.JSONKey, child.RuntimeApply)
		}
	}
}

func TestRadiusDotPathAndValidation(t *testing.T) {
	tmp := t.TempDir()
	cm, err := NewConfigManager(tmp+"/config.json", tmp+"/install.json", tmp+"/identities.json")
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}
	for key, value := range map[string]string{
		"radius.enabled":      "true",
		"radius.listen":       "192.168.1.1:1812",
		"radius.secrets_file": "/etc/tollgate/radius-clients.conf",
		"radius.mode":         "pap",
		"radius.session_unit": "time",
	} {
		if err := SetDotPath(cm, key, value); err != nil {
			t.Fatalf("SetDotPath(%s=%s): %v", key, value, err)
		}
	}
	loaded, err := LoadConfig(tmp + "/config.json")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !loaded.Radius.Enabled ||
		loaded.Radius.Listen != "192.168.1.1:1812" ||
		loaded.Radius.SecretsFile != "/etc/tollgate/radius-clients.conf" ||
		loaded.Radius.Mode != "pap" ||
		loaded.Radius.SessionUnit != "time" {
		t.Fatalf("loaded radius = %+v", loaded.Radius)
	}
	for key, value := range map[string]string{
		"radius.mode":         "radsec", // not selectable until feature-flagged
		"radius.session_unit": "bytes",  // not supported yet
	} {
		if err := SetDotPath(cm, key, value); err == nil {
			t.Errorf("SetDotPath(%s=%s) accepted an unselectable value", key, value)
		}
	}
}

func TestRadiusApplyDefaults(t *testing.T) {
	var zero RadiusConfig
	zero.ApplyDefaults()
	if zero.Enabled {
		t.Fatal("ApplyDefaults enabled the responder")
	}
	if zero.Listen != "127.0.0.1:1812" || zero.Mode != "pap" || zero.SessionUnit != "time" {
		t.Fatalf("legacy zero defaults = %+v", zero)
	}

	// Explicit saved values survive ApplyDefaults.
	saved := DefaultRadiusConfig()
	saved.Enabled = true
	saved.Listen = "10.0.0.1:1812"
	saved.SecretsFile = "/etc/tollgate/radius-clients.conf"
	saved.ApplyDefaults()
	if !saved.Enabled || saved.Listen != "10.0.0.1:1812" || saved.SecretsFile != "/etc/tollgate/radius-clients.conf" {
		t.Fatalf("ApplyDefaults overwrote explicit values: %+v", saved)
	}
}
