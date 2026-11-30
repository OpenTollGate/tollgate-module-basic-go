// Package advertpublish sends a TollGate's kind-10021 advertisement to Nostr
// relays, so a gate can be found by a customer who is not already on its network.
//
// # Why this exists
//
// CreateAdvertisement builds and signs the event, and the HTTP server serves it
// as the body of GET /. Nothing ever sends it to a relay, so a TollGate is
// discoverable only by a client that is already connected to it — which is the
// opposite of what advertisement is for. This package is the missing sender.
//
// # Default off, and why that is not caution
//
// An advertisement says that an address sells bandwidth, at what price, and when
// it is up. For a gate on someone's home connection that is a disclosure about
// where they live, so it stays off until an operator turns it on. Publish
// publishes only what the caller put in the event: no field is inferred, and an
// empty event is refused rather than sent as a blank claim.
//
// # An advertisement is a hint
//
// This package does not change what an advertisement proves, which is only that
// the author wrote it. A customer must still ask the gate for its terms and pay
// through the normal path; nothing here may be treated as an identity or as a
// price to trust. That is why the package publishes and nothing else: it does not
// read advertisements, and no gate decision may depend on one.
package advertpublish

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// Kind is the advertisement's event kind. It is TIP-01's, not a private one:
// publishing an existing event unchanged is the whole point.
const Kind = 10021

// maxPublishTTL bounds one publish attempt. The gate's own loop decides when to
// republish; this only stops a dead relay set from blocking the caller.
const maxPublishTTL = 20 * time.Second

// ErrEmptyEvent reports an attempt to publish an event with no tags. An
// advertisement with nothing in it claims nothing and would only confuse a
// client that listed it, so it is refused here rather than sent.
var ErrEmptyEvent = errors.New("advertpublish: refusing to publish an advertisement with no tags")

// ErrNoRelayAccepted reports that every relay refused the event. It is an error
// and not a log line because "announced" has to mean a relay accepted it: a gate
// that believes it advertised while nothing carries the event is worse than one
// that knows it did not.
var ErrNoRelayAccepted = errors.New("advertpublish: no relay accepted the advertisement")

// RelayFailure is one relay's refusal, kept so the caller can log which relays
// disagree without parsing an error string.
type RelayFailure struct {
	URL string
	Err error
}

// Result is the outcome of one publish. Accepted counts relays that took the
// event; Failed names the ones that did not.
type Result struct {
	Accepted int
	Failed   []RelayFailure
}

// OK reports whether at least one relay accepted the event.
func (r Result) OK() bool { return r.Accepted > 0 }

// Publisher sends advertisements through a Nostr pool. The interface is a seam:
// the real implementation wraps nostr.SimplePool, and a test can supply a fake
// without a network.
type Publisher interface {
	// Publish hands evt to relays and reports how many accepted it.
	Publish(ctx context.Context, relays []string, evt nostr.Event) (Result, error)
}

// Pool wraps a nostr.SimplePool as a Publisher.
type Pool struct {
	// Pool is the relay pool. A nil pool makes Publish return an error rather
	// than panic, because a gate that loses its pool must not take the process
	// down.
	Pool *nostr.SimplePool
	// Timeout bounds one publish. Zero means maxPublishTTL.
	Timeout time.Duration
}

// Publish implements Publisher.
//
// Every relay's answer is drained: PublishMany streams results, and a caller that
// ignores the stream cannot tell "accepted by three relays" from "accepted by
// none". A refusal by one relay is recorded and does not fail the publish, because
// one dead relay among several must not hide an advertisement that did land
// elsewhere; zero acceptances IS a failure.
func (p Pool) Publish(ctx context.Context, relays []string, evt nostr.Event) (Result, error) {
	if p.Pool == nil {
		return Result{}, errors.New("advertpublish: nil relay pool")
	}
	if len(relays) == 0 {
		return Result{}, errors.New("advertpublish: no relays configured")
	}
	ttl := p.Timeout
	if ttl <= 0 {
		ttl = maxPublishTTL
	}
	ctx, cancel := context.WithTimeout(ctx, ttl)
	defer cancel()

	var result Result
	for r := range p.Pool.PublishMany(ctx, relays, evt) {
		if r.Error != nil {
			result.Failed = append(result.Failed, RelayFailure{URL: r.RelayURL, Err: r.Error})
			continue
		}
		result.Accepted++
	}
	return result, nil
}

// PublisherFunc adapts a function to Publisher, which keeps the tests short.
type PublisherFunc func(ctx context.Context, relays []string, evt nostr.Event) (Result, error)

// Publish implements Publisher.
func (f PublisherFunc) Publish(ctx context.Context, relays []string, evt nostr.Event) (Result, error) {
	return f(ctx, relays, evt)
}

// Config is the operator's advertisement settings. The zero value is off.
type Config struct {
	// Enabled turns publishing on. It is false by default and nothing in this
	// package publishes without it.
	Enabled bool `json:"enabled"`
	// Relays are the relays to publish to. An empty list with Enabled true is a
	// configuration error the caller must surface, not a silent no-op.
	Relays []string `json:"relays,omitempty"`
	// Republish is how often to send the advertisement again, so a relay that
	// dropped it re-learns the gate. Zero means hourly, which is short enough
	// that a dead relay forgets nobody for long and long enough not to spam.
	Republish time.Duration `json:"republish,omitempty"`
}

// DefaultRepublish is the interval used when Config.Republish is zero.
const DefaultRepublish = time.Hour

// Validate reports whether the configuration can publish at all. It exists so a
// caller that has Enabled true and no relays finds out at configuration time
// rather than discovering it from an empty result later.
func (c Config) Validate() error {
	if !c.Enabled {
		return nil
	}
	if len(c.Relays) == 0 {
		return errors.New("advertpublish: enabled with no relays configured")
	}
	for i, r := range c.Relays {
		if r == "" {
			return fmt.Errorf("advertpublish: relay %d is empty", i)
		}
	}
	return nil
}

// Interval is the republish interval, with the default applied.
func (c Config) Interval() time.Duration {
	if c.Republish <= 0 {
		return DefaultRepublish
	}
	return c.Republish
}

// Run publishes evt on the configured interval until ctx is cancelled.
//
// The first publish happens immediately: an operator who has just turned this on
// should not wait an hour to be findable. Every failure is reported through onErr
// so the caller can log it; one relay refusing is not a failure of the run, and
// zero acceptances is, but neither stops the loop -- the next tick is the retry.
//
// A nil onErr is allowed and discards the reports.
func Run(ctx context.Context, pub Publisher, cfg Config, evt func() (nostr.Event, error), onErr func(error)) {
	if onErr == nil {
		onErr = func(error) {}
	}
	if !cfg.Enabled {
		return
	}
	if err := cfg.Validate(); err != nil {
		onErr(err)
		return
	}

	publishOnce := func() {
		e, err := evt()
		if err != nil {
			onErr(fmt.Errorf("advertpublish: build: %w", err))
			return
		}
		if err := checkEvent(e); err != nil {
			onErr(err)
			return
		}
		res, err := pub.Publish(ctx, cfg.Relays, e)
		if err != nil {
			onErr(err)
			return
		}
		for _, f := range res.Failed {
			onErr(fmt.Errorf("advertpublish: relay %s refused: %w", f.URL, f.Err))
		}
		if !res.OK() {
			onErr(ErrNoRelayAccepted)
		}
	}

	publishOnce()
	ticker := time.NewTicker(cfg.Interval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			publishOnce()
		}
	}
}

// checkEvent refuses an advertisement that claims nothing. The signed event is
// built by the caller, so this is the one place that can reject an empty one
// before it is sent.
func checkEvent(evt nostr.Event) error {
	if evt.Kind != Kind {
		return fmt.Errorf("advertpublish: event kind %d is not the advertisement kind %d", evt.Kind, Kind)
	}
	if len(evt.Tags) == 0 {
		return ErrEmptyEvent
	}
	if evt.Sig == "" {
		return errors.New("advertpublish: refusing to publish an unsigned advertisement")
	}
	return nil
}

// mu protects nothing yet; it is here so a future in-place cache of the last
// published event has one obvious lock. Keeping it out of Publish means Publish
// stays a pure function of its arguments.
var _ = sync.Mutex{}
