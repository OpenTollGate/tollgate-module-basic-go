package exitproto

import (
	"context"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// Querier is one relay the reader can ask. Relay implements it; tests use a
// fake.
type Querier interface {
	Query(ctx context.Context, filters nostr.Filters) ([]*nostr.Event, error)
}

// RelaySource queries every configured relay and merges the answers, one
// event per id. A failing relay is skipped: one relay refusing an answer must
// not hide the others'.
type RelaySource struct {
	Relays  []Querier
	Timeout time.Duration
}

// Certificates asks each relay for one exit's certificates.
func (s RelaySource) Certificates(ctx context.Context, exit string, since, until int64) ([]*nostr.Event, error) {
	return s.query(ctx, CertificateFilter(exit, since, until))
}

// Reports asks each relay for one exit's reports.
func (s RelaySource) Reports(ctx context.Context, exit string, since int64) ([]*nostr.Event, error) {
	return s.query(ctx, ReportFilter(exit, since))
}

// Proofs asks each relay for one exit's proofs.
func (s RelaySource) Proofs(ctx context.Context, exit string, since int64) ([]*nostr.Event, error) {
	return s.query(ctx, ProofFilter(exit, since))
}

func (s RelaySource) query(ctx context.Context, filter nostr.Filter) ([]*nostr.Event, error) {
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	filters := nostr.Filters{filter}
	seen := make(map[string]struct{})
	var out []*nostr.Event
	for _, relay := range s.Relays {
		events, err := relay.Query(ctx, filters)
		if err != nil {
			continue
		}
		for _, ev := range events {
			if ev == nil || ev.ID == "" {
				continue
			}
			if _, ok := seen[ev.ID]; ok {
				continue
			}
			seen[ev.ID] = struct{}{}
			out = append(out, ev)
		}
	}
	return out, nil
}
