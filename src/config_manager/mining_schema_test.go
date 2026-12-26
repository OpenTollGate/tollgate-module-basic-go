package config_manager

import "testing"

func findMiningSchemaField(t *testing.T) FieldSchema {
	t.Helper()
	for _, f := range GetConfigSchema() {
		if f.JSONKey == "mining" {
			return f
		}
	}
	t.Fatal("mining schema field not found")
	return FieldSchema{}
}

func miningChild(t *testing.T, fields []FieldSchema, key string) FieldSchema {
	t.Helper()
	for _, f := range fields {
		if f.JSONKey == key {
			return f
		}
	}
	t.Fatalf("mining schema child %q not found", key)
	return FieldSchema{}
}

func TestMiningSchemaContract(t *testing.T) {
	mining := findMiningSchemaField(t)
	if mining.Type != "object" || mining.Editable == false || mining.Required {
		t.Fatalf("mining field shape = %+v", mining)
	}
	enabled := miningChild(t, mining.Children, "enabled")
	if enabled.Default != false {
		t.Fatalf("enabled default = %v, want false (opt-in)", enabled.Default)
	}
	backend := miningChild(t, mining.Children, "backend")
	if backend.Default != "stratum_v1" || len(backend.Enum) != 2 {
		t.Fatalf("backend schema = %+v", backend)
	}
	poolMode := miningChild(t, mining.Children, "pool_mode")
	if poolMode.Default != "custom" || len(poolMode.Enum) != 4 {
		t.Fatalf("pool_mode schema = %+v", poolMode)
	}
	port := miningChild(t, mining.Children, "listen_port")
	if port.Default != 3333 || port.Min != 1 || port.Max != 65535 {
		t.Fatalf("listen_port schema = %+v", port)
	}
	poolPassword := miningChild(t, mining.Children, "pool_password")
	if !poolPassword.Secret {
		t.Fatal("pool_password must be marked Secret (write-only)")
	}
	v1 := miningChild(t, mining.Children, "stratum_v1")
	validate := miningChild(t, v1.Children, "validate_shares")
	if validate.Default != true {
		t.Fatalf("validate_shares default = %v, want true", validate.Default)
	}
	preauth := miningChild(t, v1.Children, "allow_preauth_stratum")
	if preauth.Default != false {
		t.Fatalf("allow_preauth_stratum default = %v, want false", preauth.Default)
	}
	v2 := miningChild(t, mining.Children, "stratum_v2")
	unit := miningChild(t, v2.Children, "unit")
	if unit.Default != "ehash" {
		t.Fatalf("stratum_v2.unit default = %v, want ehash", unit.Default)
	}
}

func TestMiningDotPathAndValidation(t *testing.T) {
	tmp := t.TempDir()
	cm, err := NewConfigManager(tmp+"/config.json", tmp+"/install.json", tmp+"/identities.json")
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}
	for key, value := range map[string]string{
		"mining.enabled":                          "true",
		"mining.backend":                          "stratum_v2",
		"mining.pool_mode":                        "pplns",
		"mining.listen_port":                      "4444",
		"mining.stratum_v1.allow_preauth_stratum": "true",
		"mining.stratum_v1.validate_shares":       "false",
		"mining.stratum_v2.unit":                  "ehash-epoch",
		"mining.stratum_v2.ehash_mint_url":        "https://mint.hashpool.dev",
	} {
		if err := SetDotPath(cm, key, value); err != nil {
			t.Fatalf("SetDotPath(%s=%s): %v", key, value, err)
		}
	}
	loaded, err := LoadConfig(tmp + "/config.json")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !loaded.Mining.Enabled || loaded.Mining.Backend != "stratum_v2" || loaded.Mining.PoolMode != "pplns" || loaded.Mining.ListenPort != 4444 {
		t.Fatalf("loaded mining = %+v", loaded.Mining)
	}
	if !loaded.Mining.StratumV1.AllowPreauthStratum || loaded.Mining.StratumV1.ValidateShares {
		t.Fatalf("loaded stratum_v1 = %+v", loaded.Mining.StratumV1)
	}
	if loaded.Mining.StratumV2.Unit != "ehash-epoch" || loaded.Mining.StratumV2.EhashMintURL != "https://mint.hashpool.dev" {
		t.Fatalf("loaded stratum_v2 = %+v", loaded.Mining.StratumV2)
	}
	for key, value := range map[string]string{
		"mining.backend":                         "bogus",
		"mining.pool_mode":                       "bogus",
		"mining.listen_port":                     "70000",
		"mining.stratum_v1.min_share_difficulty": "-1",
	} {
		if err := SetDotPath(cm, key, value); err == nil {
			t.Errorf("SetDotPath(%s=%s) accepted an invalid value", key, value)
		}
	}
}

func TestMiningApplyDefaults(t *testing.T) {
	var zero MiningConfig
	zero.ApplyDefaults()
	if zero.Enabled {
		t.Fatal("ApplyDefaults enabled mining")
	}
	if zero.Backend != "stratum_v1" || zero.PoolMode != "custom" || zero.ListenPort != 3333 || !zero.StratumV1.ValidateShares || zero.StratumV1.MinShareDifficulty != 1.0 {
		t.Fatalf("legacy zero defaults = %+v", zero)
	}
	if zero.StratumV2.Unit != "ehash" || zero.StratumV2.CDKSocket == "" || zero.StratumV2.SidecarSocket == "" {
		t.Fatalf("legacy v2 defaults = %+v", zero.StratumV2)
	}
	// An explicit saved backend keeps an explicit validate_shares=false.
	saved := DefaultMiningConfig()
	saved.StratumV1.ValidateShares = false
	saved.ApplyDefaults()
	if saved.StratumV1.ValidateShares {
		t.Fatal("ApplyDefaults overwrote explicit validate_shares=false")
	}
}
