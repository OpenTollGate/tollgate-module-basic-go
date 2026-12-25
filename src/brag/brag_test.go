package brag

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

func testKey(t *testing.T) string {
	t.Helper()
	return nostr.GeneratePrivateKey()
}

func TestValidateGeohashRejectsExactAndMissing(t *testing.T) {
	for _, ok := range []string{"e", "ezjm", "ezjmq"} {
		if err := ValidateGeohash(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "ezjmqx", "52.52,13.40", "ABC!", "ezjmq1"} {
		if err := ValidateGeohash(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestBuildEventsAreSignedAndLeakNoSensitiveData(t *testing.T) {
	sk := testKey(t)
	ev, err := BuildMilestone(sk, "10 sessions served", "ezjmq", map[string]uint64{"sessions_total": 10, "bytes_gib_bucket": 3})
	if err != nil {
		t.Fatal(err)
	}
	if ev.Kind != KindNote || ev.Sig == "" || ev.PubKey == "" {
		t.Fatalf("event not signed: %+v", ev)
	}
	if ok, err := ev.CheckSignature(); err != nil || !ok {
		t.Fatalf("signature invalid: ok=%v err=%v", ok, err)
	}
	if strings.Contains(ev.Content, sk) || strings.Contains(ev.Content, "mac") || strings.Contains(ev.Content, "192.168") {
		t.Fatalf("sensitive content in milestone: %s", ev.Content)
	}
	var gTags int
	for _, tag := range ev.Tags {
		if tag[0] == "g" {
			gTags++
			if len(tag[1]) > MaxGeohashLen {
				t.Errorf("over-precise geohash tag %q", tag[1])
			}
		}
	}
	if gTags != 5 {
		t.Fatalf("g tags = %d, want coarse prefixes e,ez,ezj,ezjm,ezjmq", gTags)
	}
	if _, err := BuildMilestone(sk, "x", "ezjmq", map[string]uint64{"client_mac": 1}); err == nil {
		t.Fatal("user/topology aggregate accepted")
	}
	if _, err := BuildMilestone(sk, "x", "ezjmq", map[string]uint64{"Bad-Key": 1}); err == nil {
		t.Fatal("bad aggregate key accepted")
	}
}

func TestWifistrEventHasNoCredentialsAndRefusesPrivate(t *testing.T) {
	sk := testKey(t)
	ev, err := BuildWifistrEvent(sk, "HomeNet-4C2B", "ezjmq", true)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Kind != KindWifistr || ev.Content != "" {
		t.Fatalf("event = %+v", ev)
	}
	joined := ""
	for _, tag := range ev.Tags {
		joined += strings.ToLower(strings.Join(tag, ":")) + "|"
		if tag[0] == "key" || tag[0] == "password" || tag[0] == "psk" {
			t.Fatalf("credential tag leaked: %v", tag)
		}
	}
	for _, want := range []string{"ssid:homenet-4c2b", "security:none", "c:true", "h:false", "g:ezjmq"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	for _, bad := range []string{"", "Private-c08r4d0r-OQ3Q", "Private-x", "private"} {
		if _, err := BuildWifistrEvent(sk, bad, "ezjmq", true); err == nil {
			t.Errorf("private/empty SSID %q accepted", bad)
		}
	}
	if _, err := BuildWifistrEvent(sk, "HomeNet-4C2B", "", true); err == nil {
		t.Fatal("missing geohash accepted")
	}
}

func TestPublisherIsOptInRateLimitedAndUsesInjectedDelivery(t *testing.T) {
	sk := testKey(t)
	var delivered []nostr.Event
	cfg := Config{Enabled: false, Geohash: "ezjmq", Relays: []string{"wss://relay.invalid"}}
	p := NewPublisher(cfg, sk, func(_ context.Context, relays []string, ev nostr.Event) error {
		delivered = append(delivered, ev)
		return nil
	})
	now := time.Unix(1_700_000_000, 0)
	p.SetNow(func() time.Time { return now })
	if err := p.PublishMilestone(context.Background(), "x", map[string]uint64{"sessions_total": 1}); err == nil {
		t.Fatal("disabled publisher wrote")
	}
	cfg.Enabled = true
	cfg.MaxPerHour = 10
	cfg.MinInterval = time.Hour
	p = NewPublisher(cfg, sk, func(_ context.Context, relays []string, ev nostr.Event) error {
		delivered = append(delivered, ev)
		return nil
	})
	p.SetNow(func() time.Time { return now })
	if err := p.PublishMilestone(context.Background(), "one", map[string]uint64{"sessions_total": 1}); err != nil {
		t.Fatal(err)
	}
	if err := p.PublishMilestone(context.Background(), "too soon", map[string]uint64{"sessions_total": 2}); err == nil {
		t.Fatal("min interval not enforced")
	}
	now = now.Add(61 * time.Minute)
	if err := p.PublishMilestone(context.Background(), "two", map[string]uint64{"sessions_total": 2}); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 2 {
		t.Fatalf("delivered = %d", len(delivered))
	}
	// Per-hour cap is independent of spacing: with MinInterval=1s, two per
	// hour are allowed and the third in the window is refused.
	capCfg := cfg
	capCfg.MinInterval = time.Second
	capCfg.MaxPerHour = 2
	capPub := NewPublisher(capCfg, sk, func(_ context.Context, _ []string, _ nostr.Event) error { return nil })
	capNow := time.Unix(1_700_100_000, 0)
	capPub.SetNow(func() time.Time { return capNow })
	for i := 0; i < 2; i++ {
		if err := capPub.PublishMilestone(context.Background(), "cap", map[string]uint64{"sessions_total": uint64(i)}); err != nil {
			t.Fatalf("cap publish %d: %v", i, err)
		}
		capNow = capNow.Add(2 * time.Second)
	}
	if err := capPub.PublishMilestone(context.Background(), "cap", map[string]uint64{"sessions_total": 3}); err == nil {
		t.Fatal("per-hour cap not enforced")
	}
	now = time.Unix(1_700_200_000, 0)
	// Wifistr can use a separate relay list and still requires geohash.
	cfg.WifistrRelays = []string{"wss://wifistr.invalid"}
	p = NewPublisher(cfg, sk, func(_ context.Context, relays []string, ev nostr.Event) error {
		delivered = append(delivered, ev)
		if len(relays) != 1 || relays[0] != "wss://wifistr.invalid" {
			t.Errorf("relays = %v", relays)
		}
		return nil
	})
	p.SetNow(func() time.Time { return now.Add(time.Hour) })
	if err := p.PublishWifistr(context.Background(), "HomeNet-4C2B", true); err != nil {
		t.Fatal(err)
	}
	if delivered[len(delivered)-1].Kind != KindWifistr {
		t.Fatal("wifistr kind not published")
	}
}
