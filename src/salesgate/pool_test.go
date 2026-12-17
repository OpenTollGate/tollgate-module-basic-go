package salesgate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nbd-wtf/go-nostr"
)

// fakeRelay is a minimal NIP-01 relay good enough to prove a publish landed: it
// accepts a websocket, takes EVENTs, and answers REQ with what it holds. It is not a
// relay implementation; it is a witness. A real relay decides whether a kind-5
// deletion actually removes a listing — this one only proves the deletion was sent
// and names the right event.
type fakeRelay struct {
	srv  *httptest.Server
	mu   sync.Mutex
	byID map[string]nostr.Event
	// accept false keeps the connection and refuses every EVENT: a relay that is up
	// but will not take this event.
	accept bool
}

func newFakeRelay(t *testing.T, accept bool) *fakeRelay {
	t.Helper()
	r := &fakeRelay{byID: map[string]nostr.Event{}, accept: accept}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
		ctx := req.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg []json.RawMessage
			if err := json.Unmarshal(data, &msg); err != nil || len(msg) < 2 {
				continue
			}
			var verb string
			_ = json.Unmarshal(msg[0], &verb)
			switch verb {
			case "EVENT":
				var ev nostr.Event
				if err := json.Unmarshal(msg[1], &ev); err != nil {
					continue
				}
				if !r.accept {
					r.reply(ctx, conn, "OK", ev.ID, false, "blocked: not accepting")
					continue
				}
				r.mu.Lock()
				r.byID[ev.ID] = ev
				r.mu.Unlock()
				r.reply(ctx, conn, "OK", ev.ID, true, "")
			case "REQ":
				var sub string
				_ = json.Unmarshal(msg[1], &sub)
				var filter struct {
					IDs []string `json:"ids"`
				}
				if len(msg) > 2 {
					_ = json.Unmarshal(msg[2], &filter)
				}
				r.mu.Lock()
				hits := make([]nostr.Event, 0, len(filter.IDs))
				for _, id := range filter.IDs {
					if ev, ok := r.byID[id]; ok {
						hits = append(hits, ev)
					}
				}
				r.mu.Unlock()
				for _, ev := range hits {
					r.reply(ctx, conn, "EVENT", sub, ev)
				}
				r.reply(ctx, conn, "EOSE", sub)
			case "CLOSE":
				return
			}
		}
	}))
	t.Cleanup(func() {
		r.srv.CloseClientConnections()
		r.srv.Close()
	})
	return r
}

func (r *fakeRelay) reply(ctx context.Context, conn *websocket.Conn, parts ...any) {
	raw, err := json.Marshal(parts)
	if err != nil {
		return
	}
	_ = conn.Write(ctx, websocket.MessageText, raw)
}

func (r *fakeRelay) url() string {
	return "ws" + strings.TrimPrefix(r.srv.URL, "http")
}

func (r *fakeRelay) has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.byID[id]
	return ok
}

func (r *fakeRelay) deletion() *nostr.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ev := range r.byID {
		if ev.Kind == 5 {
			cp := ev
			return &cp
		}
	}
	return nil
}

// The property that matters: "accepted" is what a relay said, not what was sent.
func TestPoolPublisherReportsOnlyAcceptingRelays(t *testing.T) {
	good := newFakeRelay(t, true)
	bad := newFakeRelay(t, false)
	pub := PoolPublisher{Pool: nostr.NewSimplePool(context.Background()), Relays: []string{good.url(), bad.url()}}
	advert := signedAdvert(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	accepted, err := pub.Publish(ctx, advert)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if len(accepted) != 1 || accepted[0] != good.url() {
		t.Fatalf("accepted = %v, want exactly the accepting relay %s", accepted, good.url())
	}
	if !good.has(advert.ID) {
		t.Fatal("the accepting relay does not hold the advertisement")
	}
	if bad.has(advert.ID) {
		t.Fatal("a refusing relay somehow holds the advertisement")
	}
}

func TestRelayAdvertiserRefusesToClaimAListingNobodyTook(t *testing.T) {
	bad := newFakeRelay(t, false)
	pub := PoolPublisher{Pool: nostr.NewSimplePool(context.Background()), Relays: []string{bad.url()}}
	a, err := NewRelayAdvertiser(func() (nostr.Event, error) { return signedAdvert(t), nil }, pub, testSK)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Publish(ctx); err == nil {
		t.Fatal("claimed a listing that no relay accepted")
	}
	if _, listed := a.Listed(); listed {
		t.Fatal("recorded a listing id for an unpublishable offer")
	}
}

// The cycle against a witness relay: publish, withdraw, and the relay holds a
// deletion that names the advertisement it withdraws.
func TestPublishThenWithdrawAgainstAWitnessRelay(t *testing.T) {
	good := newFakeRelay(t, true)
	pub := PoolPublisher{Pool: nostr.NewSimplePool(context.Background()), Relays: []string{good.url()}}
	a, err := NewRelayAdvertiser(func() (nostr.Event, error) { return signedAdvert(t), nil }, pub, testSK)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := a.Publish(ctx); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	listedID, listed := a.Listed()
	if !listed || listedID == "" {
		t.Fatal("nothing recorded as listed")
	}
	if err := a.Withdraw(ctx); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}
	del := good.deletion()
	if del == nil {
		t.Fatal("no deletion reached the relay")
	}
	names := false
	for _, tag := range del.Tags {
		if len(tag) >= 2 && tag[0] == "e" && tag[1] == listedID {
			names = true
		}
	}
	if !names {
		t.Fatalf("deletion does not name %s: %v", listedID, del.Tags)
	}
}

func TestPoolPublisherRefusesUnusableConfig(t *testing.T) {
	if _, err := (PoolPublisher{}).Publish(context.Background(), signedAdvert(t)); err == nil {
		t.Fatal("accepted a publisher with no pool")
	}
	pool := nostr.NewSimplePool(context.Background())
	if _, err := (PoolPublisher{Pool: pool}).Publish(context.Background(), signedAdvert(t)); err == nil {
		t.Fatal("accepted a publisher with no relays")
	}
	if _, err := (PoolLister{}).Serves(context.Background(), "abc"); err == nil {
		t.Fatal("accepted a lister with no pool")
	}
	if _, err := (PoolLister{Pool: pool}).Serves(context.Background(), ""); err == nil {
		t.Fatal("accepted an empty event id")
	}
}
