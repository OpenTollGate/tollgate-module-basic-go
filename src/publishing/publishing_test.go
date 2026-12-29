package publishing

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func TestPublishingDefaultsDisabledAndSchemaBacked(t *testing.T) {
	cfg := config_manager.NewDefaultConfig()
	if cfg.Publishing.Enabled || cfg.Publishing.Endpoint != "" || cfg.Publishing.IntervalSeconds != 300 {
		t.Fatalf("unsafe publishing defaults: %#v", cfg.Publishing)
	}
	if _, err := BuildPayload(cfg.Publishing, Aggregate{RouterCount: 3}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled publishing error = %v, want ErrDisabled", err)
	}
	var found bool
	for _, field := range config_manager.GetConfigSchema() {
		if field.JSONKey == "publishing" {
			found = true
			if field.Default != nil || len(field.Children) != 3 {
				t.Fatalf("publishing schema shape wrong: %#v", field)
			}
		}
	}
	if !found {
		t.Fatal("publishing missing from config schema")
	}
}

func TestBuildPayloadRefusesIncompleteAndInvalidInput(t *testing.T) {
	base := config_manager.PublishingConfig{Enabled: true, Endpoint: "https://metrics.example.invalid/ingest", IntervalSeconds: 300}
	cases := map[string]struct {
		mutate func(*config_manager.PublishingConfig, *Aggregate)
		want   error
	}{
		"http":     {func(c *config_manager.PublishingConfig, _ *Aggregate) { c.Endpoint = "http://metrics.example.invalid" }, ErrEndpoint},
		"missing":  {func(c *config_manager.PublishingConfig, _ *Aggregate) { c.Endpoint = "" }, ErrEndpoint},
		"short":    {func(c *config_manager.PublishingConfig, _ *Aggregate) { c.IntervalSeconds = 5 }, nil},
		"negative": {func(_ *config_manager.PublishingConfig, a *Aggregate) { a.ActiveSessions = -1 }, nil},
	}
	for name, tc := range cases {
		cfg := base
		agg := Aggregate{RouterCount: 1}
		tc.mutate(&cfg, &agg)
		if _, err := BuildPayload(cfg, agg); err == nil {
			t.Errorf("%s accepted", name)
		} else if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s error = %v, want %v", name, err, tc.want)
		}
	}
}

func TestBuildPayloadIsCoarseWhitelistOnly(t *testing.T) {
	cfg := config_manager.PublishingConfig{Enabled: true, Endpoint: "https://metrics.example.invalid/ingest", IntervalSeconds: 300}
	raw, err := BuildPayload(cfg, Aggregate{RouterCount: 4, ActiveSessions: 7, BytesServed: 12345})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]interface{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"version", "router_count", "active_sessions", "bytes_served"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("payload missing coarse field %q", key)
		}
	}
	if len(fields) != 4 {
		t.Fatalf("payload exposed extra fields: %s", raw)
	}
	s := strings.ToLower(string(raw))
	for _, forbidden := range []string{"ssid", "mac", "lat", "lon", "location", "password", "private", "topology", "peer"} {
		if strings.Contains(s, forbidden) {
			t.Errorf("payload contains sensitive concept %q: %s", forbidden, raw)
		}
	}
}
