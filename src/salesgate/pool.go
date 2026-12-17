package salesgate

// The real publisher: a go-nostr SimplePool, wired so that "accepted" means a relay
// said yes and nothing else.
//
// The drain is the whole point. PublishMany returns one result per relay on a
// channel; code that ignores the channel, or counts the attempts rather than the
// successes, reports a listing that no relay holds. This repository already learned
// that once (`cmd/tollgate-cvm/announce.go`'s publishToRelays was written because
// `_ = result` turned total publish failure into an "announced N/N" success log
// found by the #971 E2E). This file follows the same shape for advertisements.

import (
	"context"
	"fmt"

	"github.com/nbd-wtf/go-nostr"
)

// PoolPublisher publishes through a go-nostr SimplePool.
type PoolPublisher struct {
	Pool   *nostr.SimplePool
	Relays []string
}

// Publish implements RelayPublisher.
//
// A relay's refusal is collected, not fatal: one dead relay among several must not
// report the whole publish as failed when the event landed elsewhere. Zero
// acceptance IS reported through the empty slice, and the caller turns that into an
// error — that is the relay-advertiser contract.
func (p PoolPublisher) Publish(ctx context.Context, ev nostr.Event) ([]string, error) {
	if p.Pool == nil {
		return nil, fmt.Errorf("salesgate: no relay pool")
	}
	if len(p.Relays) == 0 {
		return nil, fmt.Errorf("salesgate: no relays configured")
	}
	var accepted []string
	for result := range p.Pool.PublishMany(ctx, p.Relays, ev) {
		if result.Error == nil {
			accepted = append(accepted, result.RelayURL)
		}
	}
	return accepted, nil
}

// RelayLister reads back which relays currently serve an event id.
//
// It exists because a kind-5 deletion is a request, not a guarantee: relays accept
// deletions inconsistently, and a seller that assumes it landed is again a
// withdrawn-looking seller that is still findable. A caller that wants to know must
// ask.
type RelayLister interface {
	// Serves reports the relays that returned the event with this id.
	Serves(ctx context.Context, id string) ([]string, error)
}

// PoolLister implements RelayLister over a SimplePool.
type PoolLister struct {
	Pool   *nostr.SimplePool
	Relays []string
}

// Serves implements RelayLister. It asks each relay for the id and reports those that
// answered with it.
func (l PoolLister) Serves(ctx context.Context, id string) ([]string, error) {
	if l.Pool == nil {
		return nil, fmt.Errorf("salesgate: no relay pool")
	}
	if id == "" {
		return nil, fmt.Errorf("salesgate: no event id")
	}
	var found []string
	for ev := range l.Pool.SubMany(ctx, l.Relays, nostr.Filters{{IDs: []string{id}}}) {
		found = append(found, ev.Relay.URL)
	}
	return found, nil
}
