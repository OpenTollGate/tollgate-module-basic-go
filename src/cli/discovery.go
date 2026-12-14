package cli

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/openwifi_source"
	"github.com/nbd-wtf/go-nostr"
)

// nostrQueryMany is the seam between discovery and the relay client. Tests
// replace it with a fake so the subscription's shape is asserted without a
// network; production uses a short-lived pool.
var nostrQueryMany = func(ctx context.Context, urls []string, filter nostr.Filter) ([]*nostr.Event, error) {
	pool := nostr.NewSimplePool(ctx)
	var out []*nostr.Event
	for re := range pool.FetchMany(ctx, urls, filter) {
		if re.Event != nil {
			out = append(out, re.Event)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// discoveryRelay adapts the relay client to openwifi_source.Relay.
type discoveryRelay struct {
	urls []string
}

func (r discoveryRelay) Query(ctx context.Context, f openwifi_source.Filter) ([]openwifi_source.Event, error) {
	nf := nostr.Filter{
		Kinds: f.Kinds,
		Limit: f.Limit,
		Tags:  nostr.TagMap{"g": []string{f.Geohash}},
	}
	if !f.Since.IsZero() {
		since := nostr.Timestamp(f.Since.Unix())
		nf.Since = &since
	}

	events, err := nostrQueryMany(ctx, r.urls, nf)
	if err != nil {
		return nil, err
	}

	out := make([]openwifi_source.Event, 0, len(events))
	for _, ev := range events {
		if ev == nil {
			continue
		}
		out = append(out, openwifi_source.Event{
			ID:        ev.ID,
			PubKey:    ev.PubKey,
			CreatedAt: time.Unix(int64(ev.CreatedAt), 0).UTC(),
			Tags:      tagsToStrings(ev.Tags),
		})
	}
	return out, nil
}

// VenueSuggestion is what the CLI shows for one discovered network. It is a
// suggestion only: no credential, and no decision.
type VenueSuggestion struct {
	SSID      string `json:"ssid"`
	Geohash   string `json:"geohash"`
	Security  string `json:"security,omitempty"`
	Captive   bool   `json:"captive,omitempty"`
	Hidden    bool   `json:"hidden,omitempty"`
	Author    string `json:"author"`
	EventID   string `json:"event_id"`
	CreatedAt string `json:"created_at"`
}

// discoverVenues runs one map subscription for the configured location and
// returns only networks the operator already declared. Discovery is off unless
// both a location and at least one relay are configured: the router does not
// invent either.
func discoverVenues(ctx context.Context, cfg *configView, now time.Time) ([]VenueSuggestion, error) {
	if cfg == nil {
		return nil, fmt.Errorf("no configuration")
	}
	if len(cfg.Relays) == 0 {
		return nil, fmt.Errorf("discovery is disabled: upstream_wifi.discovery_relays is empty")
	}
	if cfg.Location == "" {
		return nil, fmt.Errorf("discovery is disabled: upstream_wifi.location_geohash is empty")
	}

	declared := make([]string, 0, len(cfg.Manifest))
	for _, m := range cfg.Manifest {
		declared = append(declared, m)
	}

	suggestions, err := openwifi_source.Discover(ctx, discoveryRelay{urls: cfg.Relays}, cfg.Location, declared, now)
	if err != nil {
		return nil, err
	}

	out := make([]VenueSuggestion, 0, len(suggestions))
	for _, s := range suggestions {
		out = append(out, VenueSuggestion{
			SSID:      s.SSID,
			Geohash:   s.Geohash,
			Security:  s.Security,
			Captive:   s.Captive,
			Hidden:    s.Hidden,
			Author:    s.Author,
			EventID:   s.EventID,
			CreatedAt: s.CreatedAt.Format(time.RFC3339),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].SSID < out[j].SSID })
	return out, nil
}

// configView is the slice of configuration discovery needs, so the caller does
// not hand it a whole ConfigManager.
type configView struct {
	Location string
	Relays   []string
	Manifest []string
}

// tagsToStrings flattens go-nostr's []Tag (where Tag is []string) into the
// plain form discovery parses, keeping any tag with more than its name and
// value intact rather than truncating it.
func tagsToStrings(tags nostr.Tags) [][]string {
	out := make([][]string, 0, len(tags))
	for _, tag := range tags {
		out = append(out, append([]string(nil), tag...))
	}
	return out
}
