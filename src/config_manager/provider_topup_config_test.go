package config_manager

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The provider-funded-credit config contract.
//
// Two properties matter more than the field list:
//
//  1. the feature is INERT unless an operator opts in — a config without the
//     section (every config written before this feature existed) loads with
//     Enabled:false and does not refuse to boot, and a disabled section is
//     allowed to be partially filled in;
//  2. an ENABLED section that cannot work is refused at validation, not
//     discovered when a customer has already paid the provider. In particular
//     there is no default price: a missing one is a refusal.

func TestProviderTopupDefaultsAreDeclaredAndDisabled(t *testing.T) {
	cfg := NewDefaultConfig().ProviderTopup

	if cfg.Enabled {
		t.Fatal("provider_topup ships enabled: the feature must be inert until an operator opts in")
	}
	if cfg.PricePerMBMicroUSD != 0 {
		t.Fatalf("price_per_mb_micro_usd default = %d, want 0 (an enabled config must state its price)", cfg.PricePerMBMicroUSD)
	}
	if cfg.BTCPayBaseURL != "https://processor.silent.link" {
		t.Fatalf("btcpay_base_url default = %q", cfg.BTCPayBaseURL)
	}
	if cfg.APIBaseURL != "https://silent.link" {
		t.Fatalf("api_base_url default = %q", cfg.APIBaseURL)
	}
	if cfg.PollIntervalSeconds != 5 || cfg.CreditWaitSeconds != 180 {
		t.Fatalf("poll/credit-wait defaults = %d/%d, want 5/180", cfg.PollIntervalSeconds, cfg.CreditWaitSeconds)
	}
	// The shipped default is a disabled section, so it must validate.
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the shipped default section does not validate: %v", err)
	}
}

// A config written before this feature existed carries no provider_topup key.
// It must load, not refuse, and must carry the declared defaults — and it must
// not be written back, so an operator's file is unchanged by an upgrade.
func TestProviderTopupAbsentSectionLoadsDisabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	seed := NewDefaultConfig()
	seed.ProviderTopup = ProviderTopupConfig{}
	raw, err := json.Marshal(seed)
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	// Strip the section entirely, which is what a pre-feature config looks like.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal seed: %v", err)
	}
	delete(top, "provider_topup")
	raw, err = json.Marshal(top)
	if err != nil {
		t.Fatalf("re-marshal seed: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read seed back: %v", err)
	}

	cfg, err := EnsureDefaultConfig(path)
	if err != nil {
		t.Fatalf("EnsureDefaultConfig refused a config without provider_topup: %v", err)
	}
	if cfg.ProviderTopup.Enabled {
		t.Fatal("an absent provider_topup section loaded as enabled")
	}
	if cfg.ProviderTopup.BTCPayBaseURL != "https://processor.silent.link" {
		t.Fatalf("absent section did not take the declared defaults: btcpay_base_url = %q", cfg.ProviderTopup.BTCPayBaseURL)
	}
	if cfg.ProviderTopup.PricePerMBMicroUSD != 0 {
		t.Fatalf("absent section invented a price: %d", cfg.ProviderTopup.PricePerMBMicroUSD)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config after load: %v", err)
	}
	if string(before) != string(after) {
		t.Fatal("loading a config without provider_topup rewrote the file: an upgrade must not mutate an operator's config")
	}
}

// An operator's own section is never replaced by the defaults.
func TestProviderTopupPresentSectionIsKept(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	cfg := NewDefaultConfig()
	cfg.ProviderTopup = ProviderTopupConfig{
		Enabled:             true,
		Provider:            "silentlink",
		BTCPayBaseURL:       "https://processor.example.net",
		APIBaseURL:          "https://api.example.net",
		CredentialFile:      "/etc/tollgate/line.json",
		StateFile:           "/etc/tollgate/state.json",
		PricePerMBMicroUSD:  1100,
		MinAmountMicroUSD:   50000,
		MaxAmountMicroUSD:   20000000,
		PollIntervalSeconds: 7,
		CreditWaitSeconds:   90,
	}
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	loaded, err := EnsureDefaultConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.ProviderTopup != cfg.ProviderTopup {
		t.Fatalf("an operator's provider_topup section was changed on load:\n got %+v\nwant %+v", loaded.ProviderTopup, cfg.ProviderTopup)
	}
}

func TestProviderTopupValidate(t *testing.T) {
	valid := ProviderTopupConfig{
		Enabled:             true,
		Provider:            "silentlink",
		BTCPayBaseURL:       "https://processor.silent.link",
		APIBaseURL:          "https://silent.link",
		CredentialFile:      "/etc/tollgate/silentlink-line.json",
		StateFile:           "/etc/tollgate/provider_topup_state.json",
		PricePerMBMicroUSD:  1100,
		MinAmountMicroUSD:   50000,
		MaxAmountMicroUSD:   20000000,
		PollIntervalSeconds: 5,
		CreditWaitSeconds:   180,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("a fully specified config was refused: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*ProviderTopupConfig)
	}{
		{"empty credential path", func(c *ProviderTopupConfig) { c.CredentialFile = " " }},
		{"http btcpay url", func(c *ProviderTopupConfig) { c.BTCPayBaseURL = "http://processor.silent.link" }},
		{"empty btcpay url", func(c *ProviderTopupConfig) { c.BTCPayBaseURL = "" }},
		{"http api url", func(c *ProviderTopupConfig) { c.APIBaseURL = "http://silent.link" }},
		{"url without host", func(c *ProviderTopupConfig) { c.APIBaseURL = "https://" }},
		{"zero price", func(c *ProviderTopupConfig) { c.PricePerMBMicroUSD = 0 }},
		{"zero min", func(c *ProviderTopupConfig) { c.MinAmountMicroUSD = 0 }},
		{"min above max", func(c *ProviderTopupConfig) { c.MinAmountMicroUSD = c.MaxAmountMicroUSD + 1 }},
		{"byte conversion overflow", func(c *ProviderTopupConfig) {
			c.PricePerMBMicroUSD = 1
			c.MaxAmountMicroUSD = math.MaxUint64
		}},
		{"negative poll", func(c *ProviderTopupConfig) { c.PollIntervalSeconds = -1 }},
		{"negative credit wait", func(c *ProviderTopupConfig) { c.CreditWaitSeconds = -1 }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := valid
			tc.mutate(&c)
			err := c.Validate()
			if err == nil {
				t.Fatalf("Validate accepted %s", tc.name)
			}
			// No configured value may be echoed: credential_file is a path into a
			// secret file, and an error is a log line.
			if strings.Contains(err.Error(), valid.CredentialFile) {
				t.Fatalf("validation error leaks the credential path: %v", err)
			}
		})
	}

	// A DISABLED section is allowed to be incomplete: an operator staging a
	// rollout, and every config written before this feature, must still boot.
	disabled := ProviderTopupConfig{Enabled: false, BTCPayBaseURL: "http://insecure", PricePerMBMicroUSD: 0}
	if err := disabled.Validate(); err != nil {
		t.Fatalf("a disabled section was refused: %v", err)
	}
}

// The durable journal path is restart-only. The runtime manager refuses to move
// it, so the schema must not advertise it as a live edit that silently splits
// payment history across two stores.
func TestProviderTopupStateFileIsRestartOnly(t *testing.T) {
	schema := GetConfigSchema()
	var entry *FieldSchema
	for i := range schema {
		if schema[i].JSONKey == "provider_topup" {
			entry = &schema[i]
			break
		}
	}
	if entry == nil {
		t.Fatal("provider_topup schema entry not found")
	}
	for _, child := range entry.Children {
		if child.JSONKey != "state_file" {
			continue
		}
		if child.Editable {
			t.Fatal("provider_topup.state_file is advertised editable, but moving the journal requires a restart")
		}
		if !strings.Contains(child.Description, "restart") {
			t.Fatalf("state_file description does not state the restart requirement: %q", child.Description)
		}
		return
	}
	t.Fatal("provider_topup.state_file schema child not found")
}

func TestProviderTopupAmountInRange(t *testing.T) {
	cfg := ProviderTopupConfig{Enabled: true, MinAmountMicroUSD: 50_000, MaxAmountMicroUSD: 20_000_000}

	if !cfg.AmountInRange(50_000) || !cfg.AmountInRange(20_000_000) {
		t.Fatal("the configured bounds are exclusive; they must be inclusive")
	}
	if cfg.AmountInRange(49_999) || cfg.AmountInRange(20_000_001) {
		t.Fatal("an out-of-range amount was accepted")
	}

	cfg.Enabled = false
	if cfg.AmountInRange(1_000_000) {
		t.Fatal("a disabled section accepted an amount")
	}
}
