package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/brag"
	"github.com/nbd-wtf/go-nostr"
)

func TestPublishCommandIsOptInRateLimitedAndCredentialFree(t *testing.T) {
	old := publishRelayFn
	defer func() { publishRelayFn = old }()
	var events []nostr.Event
	publishRelayFn = func(_ context.Context, relays []string, evt nostr.Event) error {
		if len(relays) == 0 {
			t.Errorf("publish called without relays")
		}
		events = append(events, evt)
		return nil
	}
	s := newConfigCLIServer(t)

	// Disabled by default.
	if resp := s.handlePublishCommand([]string{"milestone", "x"}); resp.Success {
		t.Fatalf("disabled publisher succeeded: %+v", resp)
	}
	cfg := s.configManager.GetConfig()
	cfg.BragEnabled = true
	cfg.BragGeohash = "ezjmq"
	cfg.BragRelays = []string{"wss://relay.invalid"}
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if resp := s.handleConfigSave(string(rawCfg)); !resp.Success {
		t.Fatalf("config save: %s", resp.Error)
	}
	if resp := s.handlePublishCommand([]string{"profile", "Hermes router", "aggregate status"}); !resp.Success {
		t.Fatalf("profile: %s", resp.Error)
	}
	if resp := s.handlePublishCommand([]string{"milestone", "10 sessions", "sessions_total=10", "bytes_gib_bucket=3"}); !resp.Success {
		t.Fatalf("milestone: %s", resp.Error)
	}
	if resp := s.handlePublishCommand([]string{"heartbeat", "sessions_total=10"}); !resp.Success {
		t.Fatalf("heartbeat: %s", resp.Error)
	}
	if resp := s.handlePublishCommand([]string{"wifistr", "HomeNet-4C2B", "captive"}); !resp.Success {
		t.Fatalf("wifistr: %s", resp.Error)
	}
	if len(events) != 4 {
		t.Fatalf("events = %d, want 4", len(events))
	}
	wantKinds := []int{brag.KindProfile, brag.KindNote, brag.KindStatus, brag.KindWifistr}
	for i, ev := range events {
		if ev.Kind != wantKinds[i] || ev.Sig == "" {
			t.Errorf("event %d = kind %d sig=%q", i, ev.Kind, ev.Sig)
		}
		if ok, err := ev.CheckSignature(); err != nil || !ok {
			t.Errorf("event %d bad signature: %v", i, err)
		}
	}
	joined, _ := json.Marshal(events)
	text := string(joined)
	for _, bad := range []string{"Private-", "password", "psk", "192.168.", "mac\"", "client_ip"} {
		if strings.Contains(text, bad) {
			t.Errorf("published events contain sensitive token %q: %s", bad, text)
		}
	}
	if resp := s.handlePublishCommand([]string{"wifistr", "Private-c08r4d0r-OQ3Q"}); resp.Success {
		t.Fatal("private SSID published")
	}
	if resp := s.handlePublishCommand([]string{"milestone", "bad", "client_mac=1"}); resp.Success {
		t.Fatal("user aggregate key published")
	}
	// Rate limit: second milestone of the same kind is refused (default 1h/cap).
	if resp := s.handlePublishCommand([]string{"milestone", "again", "sessions_total=11"}); resp.Success {
		t.Fatal("rate limit not enforced across CLI calls")
	}
}
