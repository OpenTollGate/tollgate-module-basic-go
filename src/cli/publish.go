package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/openwifi_source"
	"github.com/nbd-wtf/go-nostr"
)

// nostrPublish is the relay seam. Tests replace it so the built-and-signed
// event can be inspected without a network.
var nostrPublish = func(ctx context.Context, relays []string, ev *nostr.Event) error {
	pool := nostr.NewSimplePool(ctx)
	accepted := false
	for res := range pool.PublishMany(ctx, relays, *ev) {
		if res.Error == nil {
			accepted = true
		}
	}
	if !accepted {
		return fmt.Errorf("no relay accepted the event")
	}
	return nil
}

// buildPublishEvent renders and signs one kind-38787 event for an own network.
//
// The event carries no password by construction: the tag set comes from
// PublishEntry.Tags, which has no way to express one. Publishing a credential
// would need a different, consent-checked path.
func buildPublishEvent(sk string, entry openwifi_source.PublishEntry, now time.Time) (*nostr.Event, error) {
	if strings.TrimSpace(sk) == "" {
		return nil, fmt.Errorf("publish: no signing key")
	}
	if err := entry.Validate(); err != nil {
		return nil, err
	}
	ev := &nostr.Event{
		Kind:      38787,
		CreatedAt: nostr.Timestamp(now.Unix()),
		Tags:      toNostrTags(entry.Tags(0)),
		Content:   "",
	}
	if err := ev.Sign(sk); err != nil {
		return nil, fmt.Errorf("publish: sign: %w", err)
	}
	return ev, nil
}

// publishEntry signs and sends one entry.
func publishEntry(ctx context.Context, sk string, relays []string, entry openwifi_source.PublishEntry, now time.Time) (*nostr.Event, error) {
	if len(relays) == 0 {
		return nil, fmt.Errorf("publish: no relays configured")
	}
	ev, err := buildPublishEvent(sk, entry, now)
	if err != nil {
		return nil, err
	}
	if err := nostrPublish(ctx, relays, ev); err != nil {
		return ev, err
	}
	return ev, nil
}

// isManagementSSID reports whether ssid is the router's own private network.
// Publishing the management SSID would advertise the network the operator
// administers the router over, so it is refused even though it is the
// operator's own.
func isManagementSSID(ssid, privateSSID string) bool {
	ssid = strings.TrimSpace(ssid)
	if ssid == "" {
		return false
	}
	if privateSSID != "" && ssid == privateSSID {
		return true
	}
	return strings.HasPrefix(ssid, "Private-")
}

// resolvePrivateSSID returns the management SSID to guard against.
//
// config's private_ssid is empty by default and means "keep what the router
// has", so the authoritative name is the one the private radio broadcasts —
// read here through a seam because the real source is uci. A hardware run
// published the management SSID when this consulted config alone.
func resolvePrivateSSID(cfgPrivate string, uciGet func(string) (string, error)) string {
	if uciGet != nil {
		if ssid, err := uciGet("wireless.private_radio0.ssid"); err == nil && strings.TrimSpace(ssid) != "" {
			return ssid
		}
	}
	return cfgPrivate
}

func toNostrTags(tags [][]string) nostr.Tags {
	out := make(nostr.Tags, 0, len(tags))
	for _, t := range tags {
		out = append(out, nostr.Tag(append([]string(nil), t...)))
	}
	return out
}
