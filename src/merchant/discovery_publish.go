package merchant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// DefaultRepublishSeconds is how often a running gate republishes its advert.
// Adverts are replaceable, so a republish replaces the previous one rather
// than piling up. Twenty minutes is short enough that a gate that restarts
// reappears quickly and long enough that a small relay fleet is not hammered.
const DefaultRepublishSeconds = 20 * 60

// MinRepublishSeconds is the floor. A configured interval below it is clamped
// up rather than honoured: the relay operators carrying these adverts are
// not obliged to absorb a misconfiguration.
const MinRepublishSeconds = 60

// ErrDiscoveryNotConfigured is returned when publishing is enabled but the
// operator has not said where to publish. It is an error, not a no-op:
// treating "enabled but no relays" as success would leave an operator
// believing their gate is discoverable when it is not.
var ErrDiscoveryNotConfigured = fmt.Errorf("discovery publish is enabled but no relays are configured")

// DiscoveryState is the resolved publish configuration: just enough to make
// the decision, with the config types left behind. Keeping it flat makes the
// policy testable without constructing a ConfigManager.
type DiscoveryState struct {
	Enabled bool
	Relays  []string
	Country string
}

// PublishIfEnabled is the only entry point a caller needs. It encodes the
// ordering that matters: the switch is checked BEFORE the relay list, so a
// disabled gate never opens a socket even if a stale relay list survives, and
// so "off" cannot be defeated by configuration left over from before.
func PublishIfEnabled(ctx context.Context, pub relayPublisher, st DiscoveryState, ev nostr.Event) error {
	if !st.Enabled {
		return nil
	}
	relays := relayListFromConfig(st.Relays)
	if len(relays) == 0 {
		return ErrDiscoveryNotConfigured
	}
	var tagged nostr.Event = ev
	if st.Country != "" {
		tagged = withCountry(ev, st.Country)
	}
	_, _, err := publishAdvert(ctx, pub, relays, tagged)
	return err
}

// withCountry returns a copy of ev with a country tag appended. A copy rather
// than a mutation: the same event value may be handed to the HTTP handler that
// serves GET /, and a publish must not retroactively change what that handler
// answers.
func withCountry(ev nostr.Event, country string) nostr.Event {
	tags := make(nostr.Tags, len(ev.Tags), len(ev.Tags)+1)
	copy(tags, ev.Tags)
	tags = append(tags, nostr.Tag{"country", country})
	out := ev
	out.Tags = tags
	return out
}

// relayPublisher sends one event to one relay and returns the relay's error,
// if any. It exists so the publish policy can be tested without a network:
// the production value dials a real relay, tests substitute a fake.
type relayPublisher func(ctx context.Context, url string, ev nostr.Event) error

// publishAdvert is the policy layer. It is deliberately tiny and separate
// from CreateAdvertisement so that "what we say" and "where we say it" can be
// tested apart -- the advert's contents come from config either way, and the
// only decision here is which relays, and what counts as success.
//
// Failure policy, mirroring the CVM announcement path (#980 F5): a single
// relay's refusal is NOT an error while another accepts, because one dead
// relay among several must not take down a gate that is otherwise
// discoverable. Zero acceptances IS an error -- "published" has to mean some
// relay took it.
func publishAdvert(ctx context.Context, pub relayPublisher, relays []string, ev nostr.Event) (accepted int, failed []string, err error) {
	if len(relays) == 0 {
		return 0, nil, ErrDiscoveryNotConfigured
	}
	seen := make(map[string]bool, len(relays))
	for _, url := range relays {
		// A duplicate URL is published once. Two attempts to the same relay
		// are wasted work and, for a replaceable event, ambiguous.
		if seen[url] {
			continue
		}
		seen[url] = true
		if perr := pub(ctx, url, ev); perr != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", url, perr))
			continue
		}
		accepted++
	}
	if accepted == 0 {
		return 0, failed, fmt.Errorf("advert accepted by 0 of %d relays (%d refused)", len(seen), len(failed))
	}
	return accepted, failed, nil
}

// relayListFromConfig returns the configured relays, filtered to the only
// scheme this publisher can speak. A malformed entry is dropped rather than
// silently attempted, and the caller reports the count it actually used.
func relayListFromConfig(relays []string) []string {
	out := make([]string, 0, len(relays))
	for _, r := range relays {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !strings.HasPrefix(r, "wss://") && !strings.HasPrefix(r, "ws://") {
			continue
		}
		out = append(out, r)
	}
	return out
}

// republishInterval resolves the configured interval against the floor and
// the default. It never returns 0, so a caller cannot build a ticker that
// spins.
func republishInterval(configured int) time.Duration {
	seconds := configured
	if seconds <= 0 {
		seconds = DefaultRepublishSeconds
	}
	if seconds < MinRepublishSeconds {
		seconds = MinRepublishSeconds
	}
	return time.Duration(seconds) * time.Second
}

// advertForPublish builds the advert that goes on the wire. It is
// CreateAdvertisement plus the optional country tag, and nothing else: every
// value comes from config, and no field is inferred from ambient state. If a
// future tag cannot be sourced from config, it belongs behind an explicit
// config field, not behind a guess.
func (m *Merchant) advertForPublish(country string) (nostr.Event, error) {
	raw, err := CreateAdvertisement(m.configManager, m.mintHealthTracker)
	if err != nil {
		return nostr.Event{}, err
	}
	var ev nostr.Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return nostr.Event{}, fmt.Errorf("advert is not a nostr event: %w", err)
	}
	if country != "" {
		ev.Tags = append(ev.Tags, nostr.Tag{"country", country})
	}
	return ev, nil
}
