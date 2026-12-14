package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withFakeRelay swaps the relay seam for one call and restores it.
func withFakeRelay(t *testing.T, fn func(context.Context, []string, nostr.Filter) ([]*nostr.Event, error)) {
	t.Helper()
	prev := nostrQueryMany
	nostrQueryMany = fn
	t.Cleanup(func() { nostrQueryMany = prev })
}

func nostrEvent(id, ssid, geohash string, created int64, extra ...nostr.Tag) *nostr.Event {
	tags := nostr.Tags{{"ssid", ssid}, {"g", geohash}}
	tags = append(tags, extra...)
	return &nostr.Event{
		ID:        id,
		PubKey:    "author-" + id,
		CreatedAt: nostr.Timestamp(created),
		Tags:      tags,
	}
}

func TestDiscoverVenuesAsksForTheNarrowFilter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	var got nostr.Filter
	var gotURLs []string
	withFakeRelay(t, func(_ context.Context, urls []string, f nostr.Filter) ([]*nostr.Event, error) {
		gotURLs = urls
		got = f
		return []*nostr.Event{nostrEvent("e1", "Cafe-Guest", "ezjmq", now.Unix())}, nil
	})

	cfg := &configView{
		Location: "ezjm",
		Relays:   []string{"wss://relay.example"},
		Manifest: []string{"Cafe-*"},
	}
	out, err := discoverVenues(context.Background(), cfg, now)
	require.NoError(t, err)

	assert.Equal(t, []string{"wss://relay.example"}, gotURLs)
	assert.Equal(t, []int{38787}, got.Kinds)
	assert.Equal(t, []string{"ezjm"}, got.Tags["g"], "the subscription must be scoped to the home geohash")
	require.NotNil(t, got.Since)
	assert.Equal(t, nostr.Timestamp(now.Add(-90*24*time.Hour).Unix()), *got.Since)
	assert.Equal(t, 500, got.Limit)

	require.Len(t, out, 1)
	assert.Equal(t, "Cafe-Guest", out[0].SSID)
	assert.Equal(t, "author-e1", out[0].Author)
	assert.Equal(t, "ezjmq", out[0].Geohash)
}

func TestDiscoverVenuesReturnsOnlyDeclaredNetworks(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	withFakeRelay(t, func(context.Context, []string, nostr.Filter) ([]*nostr.Event, error) {
		return []*nostr.Event{
			nostrEvent("e1", "Cafe-Guest", "ezjmq", now.Unix()),
			nostrEvent("e2", "Neighbour", "ezjmq", now.Unix()),
		}, nil
	})

	out, err := discoverVenues(context.Background(), &configView{
		Location: "ezjm",
		Relays:   []string{"wss://relay.example"},
		Manifest: []string{"Cafe-Guest"},
	}, now)
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, "Cafe-Guest", out[0].SSID)
}

func TestDiscoverVenuesIsDisabledWithoutConfiguration(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	called := false
	withFakeRelay(t, func(context.Context, []string, nostr.Filter) ([]*nostr.Event, error) {
		called = true
		return nil, nil
	})

	t.Run("no relays", func(t *testing.T) {
		_, err := discoverVenues(context.Background(), &configView{Location: "ezjm"}, now)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "discovery_relays")
	})

	t.Run("no location", func(t *testing.T) {
		_, err := discoverVenues(context.Background(), &configView{Relays: []string{"wss://relay.example"}}, now)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "location_geohash")
	})

	assert.False(t, called, "a disabled discovery must not touch the network")
}

func TestDiscoverVenuesPropagatesRelayErrors(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	withFakeRelay(t, func(context.Context, []string, nostr.Filter) ([]*nostr.Event, error) {
		return nil, errors.New("all relays failed")
	})
	_, err := discoverVenues(context.Background(), &configView{
		Location: "ezjm",
		Relays:   []string{"wss://relay.example"},
		Manifest: []string{"Cafe"},
	}, now)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "all relays failed")
}

func TestDiscoverVenuesSurfacesNoCredentials(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	withFakeRelay(t, func(context.Context, []string, nostr.Filter) ([]*nostr.Event, error) {
		return []*nostr.Event{
			nostrEvent("e1", "Cafe", "ezjmq", now.Unix(), nostr.Tag{"password", "hunter2"}),
		}, nil
	})
	out, err := discoverVenues(context.Background(), &configView{
		Location: "ezjm",
		Relays:   []string{"wss://relay.example"},
		Manifest: []string{"Cafe"},
	}, now)
	require.NoError(t, err)
	require.Len(t, out, 1)
	// VenueSuggestion has no credential field; the mapping above cannot carry
	// one even though the source event did.
	assert.NotContains(t, out[0].SSID, "hunter2")
}

func TestTagsToStringsKeepsEveryPart(t *testing.T) {
	in := nostr.Tags{{"ssid", "Cafe"}, {"g", "ezjmq"}, {"a", "38787:pk:d"}}
	out := tagsToStrings(in)
	require.Len(t, out, 3)
	assert.Equal(t, []string{"a", "38787:pk:d"}, out[2], "a tag with more fields must not be truncated")
}
