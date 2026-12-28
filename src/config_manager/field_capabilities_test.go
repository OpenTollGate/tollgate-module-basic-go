package config_manager

import (
	"encoding/json"
	"strings"
	"testing"
)

func walkSchema(fields []FieldSchema, prefix string, visit func(path string, field FieldSchema)) {
	for _, field := range fields {
		path := field.JSONKey
		if prefix != "" {
			path = prefix + "." + path
		}
		visit(path, field)
		walkSchema(field.Children, path, visit)
	}
}

func schemaFieldByPath(path string) *FieldSchema {
	var found *FieldSchema
	walkSchema(GetConfigSchema(), "", func(p string, field FieldSchema) {
		if p == path {
			copy := field
			found = &copy
		}
	})
	return found
}

func TestEveryConfigSchemaFieldDeclaresCapabilities(t *testing.T) {
	walkSchema(GetConfigSchema(), "", func(path string, field FieldSchema) {
		switch field.ReadTier {
		case ReadTierPublic, ReadTierOwnerOnly, ReadTierWriteOnly:
		default:
			t.Errorf("%s has unknown read_tier %q", path, field.ReadTier)
		}
		if field.Secret && field.ReadTier != ReadTierWriteOnly {
			t.Errorf("secret field %s read_tier=%q, want write_only", path, field.ReadTier)
		}
		if !field.Secret && field.ReadTier == ReadTierWriteOnly {
			t.Errorf("non-secret field %s incorrectly marked write_only", path)
		}
		switch field.RuntimeApply {
		case RuntimeApplyLive, RuntimeApplyRestart:
		default:
			t.Errorf("%s has unknown runtime_apply %q", path, field.RuntimeApply)
		}
	})
}

func TestLiveAndConfirmationCapabilitiesAreExplicit(t *testing.T) {
	for _, path := range []string{
		"private_ssid", "private_key", "private_encryption", "admin_access",
		"upstream_wifi.vendor_ie_discovery",
	} {
		field := schemaFieldByPath(path)
		if field == nil || field.RuntimeApply != RuntimeApplyLive {
			t.Errorf("%s runtime_apply = %#v, want live", path, field)
		}
	}
	for _, path := range []string{
		"closing_mint_migration.auto_migrate",
		"mining.enabled",
	} {
		field := schemaFieldByPath(path)
		if field == nil || !field.ConfirmationRequired {
			t.Errorf("%s must require confirmation: %#v", path, field)
		}
	}
	if field := schemaFieldByPath("closing_mint_migration.auto_migrate"); field.Default != nil || field.ConfirmationRequired != true {
		t.Errorf("auto_migrate must remain opt-in and confirmation-gated: %#v", field)
	}
}

func TestSchemaJSONIncludesCapabilityMetadata(t *testing.T) {
	raw, err := json.Marshal(GetConfigSchema())
	if err != nil {
		t.Fatal(err)
	}
	var parsed []map[string]interface{}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed) == 0 {
		t.Fatal("config schema empty")
	}
	for _, key := range []string{"read_tier", "confirmation_required", "destructive", "runtime_apply"} {
		if _, ok := parsed[0][key]; !ok {
			t.Errorf("schema JSON omits explicit capability field %q: %v", key, parsed[0])
		}
	}
	if !strings.Contains(string(raw), `"read_tier":"write_only"`) {
		t.Fatal("schema JSON must expose write_only for secret fields")
	}
}
