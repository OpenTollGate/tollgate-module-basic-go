package config_manager

import (
	"strings"
	"testing"
)

func TestPrivateSSIDOperatorDescriptionExplainsSharedPseudonym(t *testing.T) {
	var field *FieldSchema
	for _, f := range GetConfigSchema() {
		if f.JSONKey == "private_ssid_operator" {
			ff := f
			field = &ff
			break
		}
	}
	if field == nil {
		t.Fatal("private_ssid_operator field not found in schema")
	}
	if !field.Editable {
		t.Fatal("private_ssid_operator must stay editable from the admin board")
	}
	for _, want := range []string{
		"All TollGate operators share c08r4d0r",
		"shared pseudonym",
		"cobrador",
		"Spanish and Portuguese",
		"fee collector",
		"Empty keeps the stored token",
	} {
		if !strings.Contains(field.Description, want) {
			t.Errorf("description missing %q: %s", want, field.Description)
		}
	}
}
