package config_manager

import (
	"encoding/json"
	"testing"
)

// TestDiscoveryPublishRoundTrips is the config-side half of the acceptance
// rows: what an operator writes in the config file must arrive at the
// publisher unchanged, and an ABSENT section must be inert. The second half
// matters more than the first -- a default that accidentally enabled
// publishing would put every gate's price on a relay nobody asked for.
func TestDiscoveryPublishRoundTrips(t *testing.T) {
	in := `{"discovery_publish":{"enabled":true,"relays":["wss://relay.a"],"country":"DE","republish_seconds":300}}`
	var cfg Config
	if err := json.Unmarshal([]byte(in), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !cfg.DiscoveryPublish.Enabled {
		t.Fatal("enabled did not round-trip")
	}
	if len(cfg.DiscoveryPublish.Relays) != 1 || cfg.DiscoveryPublish.Relays[0] != "wss://relay.a" {
		t.Fatalf("relays = %v", cfg.DiscoveryPublish.Relays)
	}
	if cfg.DiscoveryPublish.Country != "DE" || cfg.DiscoveryPublish.RepublishSeconds != 300 {
		t.Fatalf("country/interval = %q/%d", cfg.DiscoveryPublish.Country, cfg.DiscoveryPublish.RepublishSeconds)
	}
}

// TestDiscoveryPublishAbsentSectionIsInert -- the default state. A config with
// no discovery_publish at all must decode to disabled with no relays.
func TestDiscoveryPublishAbsentSectionIsInert(t *testing.T) {
	var empty Config
	if err := json.Unmarshal([]byte(`{}`), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.DiscoveryPublish.Enabled {
		t.Fatal("an absent discovery_publish section decoded as enabled")
	}
	if len(empty.DiscoveryPublish.Relays) != 0 {
		t.Fatalf("an absent section produced relays: %v", empty.DiscoveryPublish.Relays)
	}
	if empty.DiscoveryPublish.Country != "" {
		t.Fatalf("an absent section produced a country: %q", empty.DiscoveryPublish.Country)
	}
}

// TestDiscoveryPublishEnabledWithoutRelaysIsRepresentable -- config permits
// the combination; the PUBLISHER is what refuses it. Asserting the split here
// keeps the refusal in one place instead of scattering validation.
func TestDiscoveryPublishEnabledWithoutRelaysIsRepresentable(t *testing.T) {
	var cfg Config
	if err := json.Unmarshal([]byte(`{"discovery_publish":{"enabled":true}}`), &cfg); err != nil {
		t.Fatalf("config must be able to express enabled-with-no-relays: %v", err)
	}
	if !cfg.DiscoveryPublish.Enabled {
		t.Fatal("enabled lost")
	}
	if len(cfg.DiscoveryPublish.Relays) != 0 {
		t.Fatalf("relays appeared from nowhere: %v", cfg.DiscoveryPublish.Relays)
	}
}
