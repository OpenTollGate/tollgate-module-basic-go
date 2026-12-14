package exitproto

import (
	"context"
	"fmt"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// Relay is one Nostr relay the reader queries.
type Relay struct {
	URL     string
	Timeout time.Duration
}

// Query subscribes with filters, collects the stored events, and returns
// after the relay's end-of-stored-events. A live event after EOSE is not
// collected: reputation reads are snapshots.
func (r Relay) Query(ctx context.Context, filters nostr.Filters) ([]*nostr.Event, error) {
	if r.URL == "" {
		return nil, fmt.Errorf("relay: empty URL")
	}
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	relay, err := nostr.RelayConnect(ctx, r.URL)
	if err != nil {
		return nil, fmt.Errorf("relay %s: %w", r.URL, err)
	}
	defer relay.Close()
	sub, err := relay.Subscribe(ctx, filters)
	if err != nil {
		return nil, fmt.Errorf("relay %s: subscribe: %w", r.URL, err)
	}
	var events []*nostr.Event
	for {
		select {
		case ev, ok := <-sub.Events:
			if !ok {
				return events, nil
			}
			if ev != nil {
				events = append(events, ev)
			}
		case <-sub.EndOfStoredEvents:
			return events, nil
		case reason := <-sub.ClosedReason:
			return events, fmt.Errorf("relay %s closed the subscription: %s", r.URL, reason)
		case <-ctx.Done():
			return events, ctx.Err()
		}
	}
}

// CertificateFilter asks for one exit's certificates.
func CertificateFilter(exit string, since, until int64) nostr.Filter {
	s, u := nostr.Timestamp(since), nostr.Timestamp(until)
	return nostr.Filter{
		Kinds:   []int{30078},
		Authors: []string{exit},
		Tags:    nostr.TagMap{"t": []string{TTag}},
		Since:   &s,
		Until:   &u,
	}
}

// ReportFilter asks for one exit's reports.
func ReportFilter(exit string, since int64) nostr.Filter {
	s := nostr.Timestamp(since)
	return nostr.Filter{
		Kinds: []int{30078},
		Tags:  nostr.TagMap{"p": []string{exit}, "t": []string{ReportT}},
		Since: &s,
	}
}

// ProofFilter asks for one exit's OpenTimestamps proofs.
func ProofFilter(exit string, since int64) nostr.Filter {
	s := nostr.Timestamp(since)
	return nostr.Filter{
		Kinds:   []int{ProofKind},
		Authors: []string{exit},
		Since:   &s,
	}
}

// NameFilter asks for names of the given report keys.
func NameFilter(reportKeys []string, since int64) nostr.Filter {
	d := make([]string, 0, len(reportKeys))
	for _, key := range reportKeys {
		d = append(d, NamedT+":"+key)
	}
	s := nostr.Timestamp(since)
	return nostr.Filter{
		Kinds: []int{30078},
		Tags:  nostr.TagMap{"d": d, "t": []string{NamedT}},
		Since: &s,
	}
}
