package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/openwifi_source"
	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A fixed key so the signature can be verified without randomness.
const testSK = "0000000000000000000000000000000000000000000000000000000000000003"

func withFakePublisher(t *testing.T, fn func(context.Context, []string, *nostr.Event) error) {
	t.Helper()
	prev := nostrPublish
	nostrPublish = fn
	t.Cleanup(func() { nostrPublish = prev })
}

func TestBuildPublishEventIsSignedAndCredentialFree(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	entry := openwifi_source.PublishEntry{
		SSID:     "!TollGate-AB12",
		Geohash:  "ezjmq",
		Security: "None",
		Captive:  true,
	}

	ev, err := buildPublishEvent(testSK, entry, now)
	require.NoError(t, err)

	assert.Equal(t, 38787, ev.Kind)
	assert.Equal(t, int64(1_800_000_000), int64(ev.CreatedAt))
	okSig, err := ev.CheckSignature()
	require.NoError(t, err)
	assert.True(t, okSig, "the event must carry a valid signature")
	wantPub, err := nostr.GetPublicKey(testSK)
	require.NoError(t, err)
	assert.Equal(t, wantPub, ev.PubKey)

	for _, tag := range ev.Tags {
		require.NotEmpty(t, tag)
		assert.NotEqual(t, "password", strings.ToLower(tag[0]), "a password must never be published here")
	}

	// The tag set is exactly what the pure builder produced.
	got := make([][]string, 0, len(ev.Tags))
	for _, tag := range ev.Tags {
		got = append(got, []string(tag))
	}
	assert.Equal(t, entry.Tags(0), got)
}

func TestBuildPublishEventRefusesBadInput(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	valid := openwifi_source.PublishEntry{SSID: "Cafe", Geohash: "ezjmq", Security: "None"}

	if _, err := buildPublishEvent("", valid, now); err == nil {
		t.Fatal("an empty signing key must be refused")
	}

	wpa := valid
	wpa.Security = "WPA2"
	if _, err := buildPublishEvent(testSK, wpa, now); err == nil {
		t.Fatal("a password-protected network must not be published without consent")
	}

	noGeo := valid
	noGeo.Geohash = ""
	if _, err := buildPublishEvent(testSK, noGeo, now); err == nil {
		t.Fatal("an entry without a geohash must be refused")
	}
}

func TestPublishEntrySendsTheSignedEvent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	var sent *nostr.Event
	var relays []string
	withFakePublisher(t, func(_ context.Context, r []string, ev *nostr.Event) error {
		relays = r
		sent = ev
		return nil
	})

	entry := openwifi_source.PublishEntry{SSID: "Cafe", Geohash: "ezjmq", Security: "None"}
	ev, err := publishEntry(context.Background(), testSK, []string{"wss://relay.example"}, entry, now)
	require.NoError(t, err)
	require.NotNil(t, sent)
	assert.Equal(t, ev.ID, sent.ID)
	assert.Equal(t, []string{"wss://relay.example"}, relays)
	okSent, err := sent.CheckSignature()
	require.NoError(t, err)
	assert.True(t, okSent)
}

func TestPublishEntryRequiresRelays(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	entry := openwifi_source.PublishEntry{SSID: "Cafe", Geohash: "ezjmq", Security: "None"}
	if _, err := publishEntry(context.Background(), testSK, nil, entry, now); err == nil {
		t.Fatal("publishing to no relays must be refused")
	}
}

func TestPublishEntrySurfacesRelayFailure(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	withFakePublisher(t, func(context.Context, []string, *nostr.Event) error {
		return errors.New("all relays rejected the event")
	})
	entry := openwifi_source.PublishEntry{SSID: "Cafe", Geohash: "ezjmq", Security: "None"}
	_, err := publishEntry(context.Background(), testSK, []string{"wss://relay.example"}, entry, now)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "all relays rejected")
}

func TestIsManagementSSID(t *testing.T) {
	cases := []struct {
		ssid, private string
		want          bool
	}{
		{"Private-c08r4d0r-AB12", "", true},
		{"MyManagement", "MyManagement", true},
		{"!TollGate-AB12", "Private-x-AB12", false},
		{"Cafe-Guest", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		if got := isManagementSSID(c.ssid, c.private); got != c.want {
			t.Errorf("isManagementSSID(%q, %q) = %v, want %v", c.ssid, c.private, got, c.want)
		}
	}
}

// The management SSID is a device fact: config's private_ssid is empty by
// default, so a guard that reads config alone misses it. This pins the UCI
// lookup as the authoritative source, which is what a hardware run caught.
func TestResolvePrivateSSID(t *testing.T) {
	uciReturns := func(value string, err error) func(string) (string, error) {
		return func(string) (string, error) { return value, err }
	}

	assert.Equal(t, "noderunner-9BD4", resolvePrivateSSID("", uciReturns("noderunner-9BD4", nil)))
	assert.Equal(t, "noderunner-9BD4", resolvePrivateSSID("stale-config", uciReturns("noderunner-9BD4", nil)))
	assert.Equal(t, "from-config", resolvePrivateSSID("from-config", uciReturns("", nil)))
	assert.Equal(t, "from-config", resolvePrivateSSID("from-config", uciReturns("", errors.New("uci missing"))))
	assert.Equal(t, "from-config", resolvePrivateSSID("from-config", nil))
}

func TestPublishEntryRetriesTheSameSignedEvent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	prev := publishRetryDelay
	publishRetryDelay = func(int) time.Duration { return 0 }
	t.Cleanup(func() { publishRetryDelay = prev })

	var ids []string
	attempts := 0
	withFakePublisher(t, func(_ context.Context, _ []string, ev *nostr.Event) error {
		attempts++
		ids = append(ids, ev.ID)
		if attempts < 3 {
			return errors.New("relay said 503")
		}
		return nil
	})

	entry := openwifi_source.PublishEntry{SSID: "Cafe", Geohash: "ezjmq", Security: "None"}
	_, err := publishEntry(context.Background(), testSK, []string{"wss://relay.example"}, entry, now)
	require.NoError(t, err)
	assert.Equal(t, 3, attempts)
	// One event, retried: the id must not change between attempts.
	assert.Len(t, ids, 3)
	assert.Equal(t, ids[0], ids[1])
	assert.Equal(t, ids[1], ids[2])
}

func TestPublishEntryGivesUpAfterBoundedAttempts(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	prev := publishRetryDelay
	publishRetryDelay = func(int) time.Duration { return 0 }
	t.Cleanup(func() { publishRetryDelay = prev })

	attempts := 0
	withFakePublisher(t, func(context.Context, []string, *nostr.Event) error {
		attempts++
		return errors.New("all relays refused")
	})

	entry := openwifi_source.PublishEntry{SSID: "Cafe", Geohash: "ezjmq", Security: "None"}
	_, err := publishEntry(context.Background(), testSK, []string{"wss://relay.example"}, entry, now)
	require.Error(t, err)
	assert.Equal(t, publishAttempts, attempts)
	assert.Contains(t, err.Error(), "after 3 attempts")
}

func TestResolveGuestSSID(t *testing.T) {
	lookup := func(values map[string]string) func(string) (string, error) {
		return func(key string) (string, error) {
			if v, ok := values[key]; ok {
				return v, nil
			}
			return "", errors.New("not found")
		}
	}

	assert.Equal(t, "TollGate-9BD4", resolveGuestSSID(lookup(map[string]string{
		"wireless.default_radio0.ssid": "TollGate-9BD4",
	})))
	assert.Equal(t, "guest-1", resolveGuestSSID(lookup(map[string]string{
		"wireless.guest_radio0.ssid": "guest-1",
	})))
	assert.Equal(t, "", resolveGuestSSID(lookup(map[string]string{})))
	assert.Equal(t, "", resolveGuestSSID(nil))
}

func TestBuildRetractionEvent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	ev, err := buildRetractionEvent(testSK, []string{"id-a", "id-b"}, now)
	require.NoError(t, err)
	assert.Equal(t, 5, ev.Kind)
	okSig, err := ev.CheckSignature()
	require.NoError(t, err)
	assert.True(t, okSig)

	got := map[string][]string{}
	for _, tag := range ev.Tags {
		got[tag[0]] = append(got[tag[0]], tag[1])
	}
	assert.ElementsMatch(t, []string{"id-a", "id-b"}, got["e"])
	assert.Equal(t, []string{"38787"}, got["k"])

	if _, err := buildRetractionEvent(testSK, nil, now); err == nil {
		t.Fatal("an empty id list must be refused")
	}
	if _, err := buildRetractionEvent("", []string{"id-a"}, now); err == nil {
		t.Fatal("an empty signing key must be refused")
	}
}

func TestHandleUpstreamRetractRequiresIds(t *testing.T) {
	s := newConfigCLIServer(t)
	resp := s.handleUpstreamRetract(nil)
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "event id")
}
