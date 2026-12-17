package salesgate

// Withdrawing an advertisement is not the same as stopping to publish a new one.
// A listing already on a relay stays readable until something replaces or deletes
// it, so a seller that only stops publishing keeps being found while it is closed.
//
// This file implements the publish/withdraw pair against a relay, using the shapes
// the repository already has: the offer is an addressable kind-10021 event created
// and signed elsewhere (`merchant.CreateAdvertisement`), and withdrawal is a NIP-09
// kind-5 deletion naming that event.
//
// Two facts about the current repository, stated so nobody reads this as a working
// publisher: the merchant CREATES and signs a kind-10021 advertisement and logs it,
// and nothing in this Go module publishes it to a relay. So this adapter is the
// seam a publisher plugs into, not a publisher that already runs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/nbd-wtf/go-nostr"
)

// ErrNoPublisher is returned when an advertiser is asked to act with nowhere to
// publish. It is a construction error, not a runtime one: an advertiser without a
// transport cannot withdraw anything.
var ErrNoPublisher = errors.New("salesgate: no relay publisher")

// RelayPublisher publishes a signed event and returns the relays that accepted it.
// It is the only thing this file knows about the network.
type RelayPublisher interface {
	Publish(ctx context.Context, ev nostr.Event) (accepted []string, err error)
}

// EventBuilder produces the signed advertisement. It is injected so the offer's
// content stays owned by whoever owns the offer, and so a spec change does not touch
// this file.
type EventBuilder func() (nostr.Event, error)

// RelayAdvertiser publishes the offer and withdraws it by deleting the published
// event.
//
// State it keeps: the id of the advertisement currently believed to be listed. That
// id is what withdrawal must name; without it a withdrawal cannot be expressed, and
// pretending otherwise would be a lie in the log.
type RelayAdvertiser struct {
	Builder   EventBuilder
	Publisher RelayPublisher
	// Key signs the deletion request. It must be the key the advertisement was signed
	// with, or the relays will refuse the deletion.
	Key string

	mu       sync.Mutex
	listedID string
}

// NewRelayAdvertiser validates the seam.
func NewRelayAdvertiser(builder EventBuilder, publisher RelayPublisher, key string) (*RelayAdvertiser, error) {
	if builder == nil {
		return nil, fmt.Errorf("salesgate: advertiser needs an event builder")
	}
	if publisher == nil {
		return nil, ErrNoPublisher
	}
	if key == "" {
		return nil, fmt.Errorf("salesgate: advertiser needs the offer's signing key")
	}
	return &RelayAdvertiser{Builder: builder, Publisher: publisher, Key: key}, nil
}

// Publish builds, signs and publishes the offer.
//
// It does not publish a second copy when one is already believed listed: a repeated
// publish of an addressable event is idempotent on the relay, but doing it on every
// evaluation would be a write per tick for no reason.
func (a *RelayAdvertiser) Publish(ctx context.Context) error {
	a.mu.Lock()
	already := a.listedID != ""
	a.mu.Unlock()
	if already {
		return nil
	}
	ev, err := a.Builder()
	if err != nil {
		return fmt.Errorf("salesgate: build advertisement: %w", err)
	}
	if ev.Kind != 10021 {
		return fmt.Errorf("salesgate: advertisement is kind %d, not the offer's 10021", ev.Kind)
	}
	if ev.ID == "" || ev.Sig == "" {
		return fmt.Errorf("salesgate: advertisement is unsigned")
	}
	accepted, err := a.Publisher.Publish(ctx, ev)
	if err != nil {
		return fmt.Errorf("salesgate: publish advertisement: %w", err)
	}
	if len(accepted) == 0 {
		// No relay took it, so nothing is listed and saying otherwise would make the
		// later withdrawal name an event nobody holds.
		return fmt.Errorf("salesgate: no relay accepted the advertisement")
	}
	a.mu.Lock()
	a.listedID = ev.ID
	a.mu.Unlock()
	return nil
}

// Withdraw publishes a kind-5 deletion for the listed advertisement.
//
// Idempotent: withdrawing twice is fine. Withdrawing when nothing is believed listed
// publishes nothing and returns nil — it does not fabricate a deletion for an unknown
// event, because that would tell relays to delete something this seller never
// published.
func (a *RelayAdvertiser) Withdraw(ctx context.Context) error {
	a.mu.Lock()
	id := a.listedID
	a.mu.Unlock()
	if id == "" {
		return nil
	}
	del := nostr.Event{
		Kind:      5,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"e", id}, {"k", "10021"}},
		Content:   "withdrawn: not selling",
	}
	if err := del.Sign(a.Key); err != nil {
		return fmt.Errorf("salesgate: sign deletion: %w", err)
	}
	accepted, err := a.Publisher.Publish(ctx, del)
	if err != nil {
		return fmt.Errorf("salesgate: publish deletion: %w", err)
	}
	if len(accepted) == 0 {
		// The listing is still readable. Keep the id so a later attempt can retry, and
		// report the failure: a withdrawn-looking seller that is still findable is the
		// exact state this seam exists to avoid.
		return fmt.Errorf("salesgate: no relay accepted the deletion; the listing may still be readable")
	}
	a.mu.Lock()
	a.listedID = ""
	a.mu.Unlock()
	return nil
}

// Listed reports the id of the advertisement believed listed, if any.
func (a *RelayAdvertiser) Listed() (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.listedID, a.listedID != ""
}

// ParseAdvertisement reads a signed advertisement produced by the merchant so an
// advertiser can be wired to it without re-implementing the offer.
func ParseAdvertisement(raw string) (nostr.Event, error) {
	var ev nostr.Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return nostr.Event{}, fmt.Errorf("salesgate: advertisement is not an event: %w", err)
	}
	if ev.Kind != 10021 {
		return nostr.Event{}, fmt.Errorf("salesgate: advertisement is kind %d, not 10021", ev.Kind)
	}
	if ev.ID == "" || ev.Sig == "" {
		return nostr.Event{}, fmt.Errorf("salesgate: advertisement is unsigned")
	}
	return ev, nil
}
