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

// publishAttempts bounds how many times one publish is retried. A relay can
// refuse transiently (503, rate limit) and a signed event is idempotent —
// relays deduplicate by id — so retrying the same event is safe.
const publishAttempts = 3

// publishRetryDelay is a seam so tests do not sleep.
var publishRetryDelay = func(attempt int) time.Duration {
	return time.Duration(attempt) * 2 * time.Second
}

// publishEntry signs and sends one entry, retrying the send.
//
// The event is built and signed once: retrying must not mint a second event,
// or the map would accumulate near-duplicates that differ only in timestamp.
func publishEntry(ctx context.Context, sk string, relays []string, entry openwifi_source.PublishEntry, now time.Time) (*nostr.Event, error) {
	if len(relays) == 0 {
		return nil, fmt.Errorf("publish: no relays configured")
	}
	ev, err := buildPublishEvent(sk, entry, now)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for attempt := 1; attempt <= publishAttempts; attempt++ {
		if err := nostrPublish(ctx, relays, ev); err == nil {
			return ev, nil
		} else {
			lastErr = err
		}
		if attempt < publishAttempts {
			select {
			case <-ctx.Done():
				return ev, ctx.Err()
			case <-time.After(publishRetryDelay(attempt)):
			}
		}
	}
	return ev, fmt.Errorf("publish: no relay accepted the event after %d attempts: %w", publishAttempts, lastErr)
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

// resolveGuestSSID returns the router's own guest network, the one an operator
// publishes. It is the first open AP the module serves, not the management one.
func resolveGuestSSID(uciGet func(string) (string, error)) string {
	if uciGet == nil {
		return ""
	}
	for _, key := range []string{
		"wireless.default_radio0.ssid",
		"wireless.guest_radio0.ssid",
		"wireless.tollgate.ssid",
	} {
		if ssid, err := uciGet(key); err == nil && strings.TrimSpace(ssid) != "" {
			return ssid
		}
	}
	return ""
}

// buildRetractionEvent signs a NIP-09 deletion for the given published events.
func buildRetractionEvent(sk string, eventIDs []string, now time.Time) (*nostr.Event, error) {
	if strings.TrimSpace(sk) == "" {
		return nil, fmt.Errorf("retract: no signing key")
	}
	tags := openwifi_source.RetractionTags(eventIDs)
	if len(tags) <= 1 {
		return nil, fmt.Errorf("retract: no event ids")
	}
	ev := &nostr.Event{
		Kind:      5,
		CreatedAt: nostr.Timestamp(now.Unix()),
		Tags:      toNostrTags(tags),
		Content:   "retracted: published in error",
	}
	if err := ev.Sign(sk); err != nil {
		return nil, fmt.Errorf("retract: sign: %w", err)
	}
	return ev, nil
}

// retractEntry signs and sends one deletion, retrying like publish does.
func retractEntry(ctx context.Context, sk string, relays []string, eventIDs []string, now time.Time) (*nostr.Event, error) {
	if len(relays) == 0 {
		return nil, fmt.Errorf("retract: no relays configured")
	}
	ev, err := buildRetractionEvent(sk, eventIDs, now)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 1; attempt <= publishAttempts; attempt++ {
		if err := nostrPublish(ctx, relays, ev); err == nil {
			return ev, nil
		} else {
			lastErr = err
		}
		if attempt < publishAttempts {
			select {
			case <-ctx.Done():
				return ev, ctx.Err()
			case <-time.After(publishRetryDelay(attempt)):
			}
		}
	}
	return ev, fmt.Errorf("retract: no relay accepted the deletion after %d attempts: %w", publishAttempts, lastErr)
}

func toNostrTags(tags [][]string) nostr.Tags {
	out := make(nostr.Tags, 0, len(tags))
	for _, t := range tags {
		out = append(out, nostr.Tag(append([]string(nil), t...)))
	}
	return out
}
