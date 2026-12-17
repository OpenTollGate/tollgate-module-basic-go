package salesgate

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nbd-wtf/go-nostr"
)

const testSK = "0000000000000000000000000000000000000000000000000000000000000003"

type recordingPublisher struct {
	mu     sync.Mutex
	events []nostr.Event
	accept int // how many relays accept; 2 means all relays listed below accept
	relays []string
	err    error
}

func (p *recordingPublisher) Publish(_ context.Context, ev nostr.Event) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, p.err
	}
	p.events = append(p.events, ev)
	if p.accept == 0 {
		return nil, nil
	}
	if p.relays == nil {
		p.relays = []string{"wss://relay.one", "wss://relay.two"}
	}
	n := p.accept
	if n > len(p.relays) {
		n = len(p.relays)
	}
	return p.relays[:n], nil
}

func (p *recordingPublisher) seen() []nostr.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]nostr.Event(nil), p.events...)
}

func signedAdvert(t *testing.T) nostr.Event {
	t.Helper()
	ev := nostr.Event{
		Kind:      10021,
		CreatedAt: nostr.Now(),
		Tags: nostr.Tags{
			{"metric", "bytes"},
			{"step_size", "1000000"},
			{"price_per_step", "cashu", "1", "sat", "https://mint.example", "1"},
		},
	}
	if err := ev.Sign(testSK); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return ev
}

func newAdvertiser(t *testing.T, pub RelayPublisher) *RelayAdvertiser {
	t.Helper()
	advert := signedAdvert(t)
	a, err := NewRelayAdvertiser(func() (nostr.Event, error) { return advert, nil }, pub, testSK)
	if err != nil {
		t.Fatalf("NewRelayAdvertiser: %v", err)
	}
	return a
}

func TestPublishRequiresAnAcceptedRelay(t *testing.T) {
	pub := &recordingPublisher{accept: 0}
	a := newAdvertiser(t, pub)
	if err := a.Publish(context.Background()); err == nil {
		t.Fatal("reported a listing that no relay accepted")
	}
	if _, listed := a.Listed(); listed {
		t.Fatal("claims to be listed after no relay accepted it")
	}
	// A later withdrawal must not fabricate a deletion for an event nobody holds.
	if err := a.Withdraw(context.Background()); err != nil {
		t.Fatalf("withdraw after a failed publish: %v", err)
	}
	for _, ev := range pub.seen() {
		if ev.Kind == 5 {
			t.Fatal("published a deletion for an advertisement no relay holds")
		}
	}
}

// Withdrawal is a deletion naming the published event. Stopping to publish would
// leave the listing readable, which is the failure this seam exists to prevent.
func TestWithdrawDeletesThePublishedEvent(t *testing.T) {
	pub := &recordingPublisher{accept: 1}
	a := newAdvertiser(t, pub)
	if err := a.Publish(context.Background()); err != nil {
		t.Fatalf("publish: %v", err)
	}
	listedID, listed := a.Listed()
	if !listed || listedID == "" {
		t.Fatal("publish did not record what is listed")
	}
	if err := a.Withdraw(context.Background()); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	events := pub.seen()
	if len(events) != 2 {
		t.Fatalf("published %d events, want the offer and one deletion", len(events))
	}
	del := events[1]
	if del.Kind != 5 {
		t.Fatalf("withdrawal is kind %d, not a NIP-09 deletion", del.Kind)
	}
	if del.Sig == "" || del.ID == "" {
		t.Fatal("deletion is unsigned")
	}
	// The deletion must name the advertisement it withdraws.
	found := false
	for _, tag := range del.Tags {
		if len(tag) >= 2 && tag[0] == "e" && tag[1] == listedID {
			found = true
		}
	}
	if !found {
		t.Fatalf("deletion does not name %s: %v", listedID, del.Tags)
	}
	if _, stillListed := a.Listed(); stillListed {
		t.Fatal("still believes itself listed after a successful withdrawal")
	}
}

// A refused deletion is not a withdrawal. The listing stays recorded so a later
// attempt can retry, and the caller is told.
func TestRefusedDeletionKeepsTheListingRecorded(t *testing.T) {
	pub := &recordingPublisher{accept: 1}
	a := newAdvertiser(t, pub)
	if err := a.Publish(context.Background()); err != nil {
		t.Fatal(err)
	}
	listedID, _ := a.Listed()

	pub.mu.Lock()
	pub.accept = 0
	pub.mu.Unlock()

	if err := a.Withdraw(context.Background()); err == nil {
		t.Fatal("a refused deletion was reported as a withdrawal")
	}
	got, still := a.Listed()
	if !still || got != listedID {
		t.Fatal("lost the listing id after a refused deletion; a retry is now impossible")
	}
}

func TestWithdrawWithNothingListedPublishesNothing(t *testing.T) {
	pub := &recordingPublisher{accept: 2}
	a := newAdvertiser(t, pub)
	if err := a.Withdraw(context.Background()); err != nil {
		t.Fatalf("withdraw with nothing listed: %v", err)
	}
	if n := len(pub.seen()); n != 0 {
		t.Fatalf("published %d events with nothing listed", n)
	}
}

func TestPublishIsNotRepeatedWhileListed(t *testing.T) {
	pub := &recordingPublisher{accept: 1}
	a := newAdvertiser(t, pub)
	if err := a.Publish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.Publish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(pub.seen()); n != 1 {
		t.Fatalf("published %d times for one listing", n)
	}
}

// An unsigned or wrong-kind offer must not reach a relay.
func TestUnusableOfferNeverReachesARelay(t *testing.T) {
	cases := map[string]EventBuilder{
		"unsigned": func() (nostr.Event, error) {
			return nostr.Event{Kind: 10021, CreatedAt: nostr.Now()}, nil
		},
		"wrong kind": func() (nostr.Event, error) { return nostr.Event{}, nil },
	}
	wrongKind := nostr.Event{Kind: 1, CreatedAt: nostr.Now()}
	if err := wrongKind.Sign(testSK); err != nil {
		t.Fatal(err)
	}
	cases["wrong kind"] = func() (nostr.Event, error) { return wrongKind, nil }

	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			pub := &recordingPublisher{accept: 2}
			a, err := NewRelayAdvertiser(build, pub, testSK)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Publish(context.Background()); err == nil {
				t.Fatal("an unusable offer was published")
			}
			if n := len(pub.seen()); n != 0 {
				t.Fatalf("%d event(s) reached the relay", n)
			}
		})
	}
}

func TestNewRelayAdvertiserRefusesIncompleteSeams(t *testing.T) {
	if _, err := NewRelayAdvertiser(nil, &recordingPublisher{}, testSK); err == nil {
		t.Fatal("accepted a nil builder")
	}
	if _, err := NewRelayAdvertiser(func() (nostr.Event, error) { return nostr.Event{}, nil }, nil, testSK); !errors.Is(err, ErrNoPublisher) {
		t.Fatalf("err = %v want ErrNoPublisher", err)
	}
	if _, err := NewRelayAdvertiser(func() (nostr.Event, error) { return nostr.Event{}, nil }, &recordingPublisher{}, ""); err == nil {
		t.Fatal("accepted an empty signing key")
	}
}

func TestPublisherErrorIsNotAListing(t *testing.T) {
	pub := &recordingPublisher{err: errors.New("all relays unreachable")}
	a := newAdvertiser(t, pub)
	if err := a.Publish(context.Background()); err == nil {
		t.Fatal("a publish error was reported as a listing")
	}
	if _, listed := a.Listed(); listed {
		t.Fatal("believes itself listed after a publish error")
	}
}

func TestParseAdvertisementRejectsUnsignedOrWrongKind(t *testing.T) {
	good := signedAdvert(t)
	raw := good.String()
	ev, err := ParseAdvertisement(raw)
	if err != nil {
		t.Fatalf("ParseAdvertisement: %v", err)
	}
	if ev.ID != good.ID {
		t.Fatal("parsed advertisement lost its id")
	}
	if _, err := ParseAdvertisement(`{"kind":10021}`); err == nil {
		t.Fatal("accepted an unsigned advertisement")
	}
	if _, err := ParseAdvertisement(`not json`); err == nil {
		t.Fatal("accepted a non-event")
	}
}
