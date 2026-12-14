package cli

import (
	"context"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"

	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The publish handler must refuse everything it cannot publish honestly, and
// must build exactly one credential-free event when it does publish.
func TestHandleUpstreamPublishGuards(t *testing.T) {
	s := newConfigCLIServer(t)

	t.Run("requires an ssid", func(t *testing.T) {
		resp := s.handleUpstreamPublish(nil)
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Error, "SSID")
	})

	t.Run("refuses the management network", func(t *testing.T) {
		resp := s.handleUpstreamPublish([]string{"Private-c08r4d0r-AB12"})
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Error, "management")
	})

	t.Run("refuses without a location", func(t *testing.T) {
		resp := s.handleUpstreamPublish([]string{"!TollGate-AB12"})
		assert.False(t, resp.Success)
		assert.Contains(t, resp.Error, "location_geohash")
	})
}

func TestHandleUpstreamPublishSignsAndSends(t *testing.T) {
	s := newConfigCLIServer(t)
	seedOwnedIdentity(t, s, "owner", testSK)

	configurePublishing(t, s, "ezjmq", []string{"wss://relay.example"})

	var sent *nostr.Event
	withFakePublisher(t, func(_ context.Context, relays []string, ev *nostr.Event) error {
		sent = ev
		assert.Equal(t, []string{"wss://relay.example"}, relays)
		return nil
	})

	resp := s.handleUpstreamPublish([]string{"!TollGate-AB12"})
	require.True(t, resp.Success, resp.Error)
	require.NotNil(t, sent)

	data, ok := resp.Data.(map[string]string)
	require.True(t, ok)
	assert.Equal(t, sent.ID, data["event_id"])

	assert.Equal(t, 38787, sent.Kind)
	okSig, err := sent.CheckSignature()
	require.NoError(t, err)
	assert.True(t, okSig)

	var tagNames, geohashes []string
	for _, tag := range sent.Tags {
		tagNames = append(tagNames, tag[0])
		if tag[0] == "g" {
			geohashes = append(geohashes, tag[1])
		}
		assert.NotEqual(t, "password", tag[0], "the published entry must carry no credential")
	}
	assert.Equal(t, "e,ez,ezj,ezjm,ezjmq", joinComma(geohashes))

	found := map[string]string{}
	for _, tag := range sent.Tags {
		if len(tag) > 1 {
			found[tag[0]] = tag[1]
		}
	}
	assert.Equal(t, "!TollGate-AB12", found["ssid"])
	assert.Equal(t, "None", found["security"])
	assert.Equal(t, "true", found["c"])
	assert.Equal(t, "false", found["h"])
}

func TestHandleUpstreamPublishRefusesWithoutIdentity(t *testing.T) {
	s := newConfigCLIServer(t)
	configurePublishing(t, s, "ezjmq", []string{"wss://relay.example"})

	// A fresh config may already carry a generated identity; the refusal path
	// is what happens when none is left.
	ids := s.configManager.GetIdentities()
	ids.OwnedIdentities = nil
	require.NoError(t, config_manager.SaveIdentities(s.configManager.IdentitiesFilePath, ids))
	require.NoError(t, s.configManager.ReloadIdentities())

	resp := s.handleUpstreamPublish([]string{"!TollGate-AB12"})
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "identity")
}

func TestPublishKeyPrefersOwner(t *testing.T) {
	s := newConfigCLIServer(t)
	seedOwnedIdentity(t, s, "other", "5100000000000000000000000000000000000000000000000000000000000001")
	seedOwnedIdentity(t, s, "owner", testSK)

	sk, err := s.publishKey()
	require.NoError(t, err)
	assert.Equal(t, testSK, sk)
}

// joinComma avoids pulling strings into this file for one assertion.
func joinComma(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ","
		}
		out += p
	}
	return out
}

// configurePublishing writes the two fields publishing needs through the real
// save+reload path, because GetConfig returns a copy.
func configurePublishing(t *testing.T, s *CLIServer, geohash string, relays []string) {
	t.Helper()
	cfg := s.configManager.GetConfig()
	cfg.UpstreamWifi.LocationGeohash = geohash
	cfg.UpstreamWifi.DiscoveryRelays = relays
	require.NoError(t, config_manager.SaveConfig(s.configManager.ConfigFilePath, cfg))
	require.NoError(t, s.configManager.ReloadConfig())
}

var _ = time.Now
