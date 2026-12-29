package config_manager

import "testing"

func TestConfigSurfaceRegistryIsValidAndComplete(t *testing.T) {
	registry := GetConfigSurfaceRegistry()
	if len(registry) == 0 {
		t.Fatal("surface registry is empty")
	}
	if err := ValidateConfigSurfaceRegistry(registry); err != nil {
		t.Fatal(err)
	}
	byPath := map[string]ConfigSurfaceEntry{}
	for _, entry := range registry {
		byPath[entry.Path] = entry
	}
	schemaNodes := 0
	walkSchema(GetConfigSchema(), "", func(path string, field FieldSchema) {
		schemaNodes++
		entry, ok := byPath[path]
		if !ok {
			t.Errorf("schema field %q missing from surface registry", path)
			return
		}
		if entry.Editable != field.Editable || entry.Secret != field.Secret ||
			entry.ReadTier != field.ReadTier || entry.RuntimeApply != field.RuntimeApply ||
			entry.ConfirmationRequired != field.ConfirmationRequired || entry.Destructive != field.Destructive {
			t.Errorf("registry metadata drifted for %q: registry=%#v schema=%#v", path, entry, field)
		}
	})
	if len(registry) != schemaNodes {
		t.Fatalf("registry rows=%d, schema nodes=%d", len(registry), schemaNodes)
	}
	if auto := byPath["closing_mint_migration.auto_migrate"]; !auto.ConfirmationRequired || !auto.Editable {
		t.Fatalf("auto_migrate row wrong: %#v", auto)
	}
	if key := byPath["private_key"]; !key.Secret || key.ReadTier != ReadTierWriteOnly {
		t.Fatalf("private_key row wrong: %#v", key)
	}
}

func TestValidateConfigSurfaceRegistryRejectsDrift(t *testing.T) {
	good := ConfigSurfaceEntry{
		Path: "log_level", ReadTier: ReadTierPublic, Editable: true,
		RuntimeApply: RuntimeApplyRestart,
		Surfaces:     []string{SurfaceConfigGet, SurfaceConfigSchema, SurfaceAdminUI, SurfaceConfigSet, SurfaceConfigApply},
	}
	badCases := map[string][]ConfigSurfaceEntry{
		"duplicate": {good, good},
		"secret-public": {{
			Path: "secret", ReadTier: ReadTierPublic, Secret: true, RuntimeApply: RuntimeApplyRestart,
			Surfaces: []string{SurfaceConfigGet, SurfaceConfigSchema, SurfaceAdminUI},
		}},
		"destructive-no-confirm": {{
			Path: "wipe", ReadTier: ReadTierPublic, Destructive: true, RuntimeApply: RuntimeApplyRestart,
			Surfaces: []string{SurfaceConfigGet, SurfaceConfigSchema, SurfaceAdminUI},
		}},
		"editable-no-write": {{
			Path: "log_level", ReadTier: ReadTierPublic, Editable: true, RuntimeApply: RuntimeApplyRestart,
			Surfaces: []string{SurfaceConfigGet, SurfaceConfigSchema, SurfaceAdminUI},
		}},
		"readonly-exposes-set": {{
			Path: "config_version", ReadTier: ReadTierPublic, RuntimeApply: RuntimeApplyRestart,
			Surfaces: []string{SurfaceConfigGet, SurfaceConfigSchema, SurfaceAdminUI, SurfaceConfigSet},
		}},
	}
	for name, entries := range badCases {
		if err := ValidateConfigSurfaceRegistry(entries); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
