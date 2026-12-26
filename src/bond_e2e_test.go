package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/mptcp_bonding"
	"github.com/nbd-wtf/go-nostr"
)

type e2eApplier struct {
	mu     sync.Mutex
	starts []mptcp_bonding.Peer
	creds  []string
	stops  int
}

func (a *e2eApplier) Start(_ context.Context, p mptcp_bonding.Peer, credential string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.starts = append(a.starts, p)
	a.creds = append(a.creds, credential)
	return nil
}

func (a *e2eApplier) Stop(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stops++
	return nil
}

type e2eProber struct{}

func (e2eProber) Probe(context.Context, mptcp_bonding.Peer) mptcp_bonding.Health {
	return mptcp_bonding.Health{Up: true}
}

func e2eAdvert(t *testing.T, endpoint string, price uint64) []byte {
	t.Helper()
	sk := nostr.GeneratePrivateKey()
	ev := &nostr.Event{
		Kind:      10021,
		CreatedAt: nostr.Now(),
		Tags: nostr.Tags{
			{"metric", "bytes"},
			{"step_size", "1048576"},
			{"price_per_step", "cashu", strconv.FormatUint(price, 10), "sat", "https://mint.example", "1"},
			{"capability", "bonding"},
			{"bonding", "mptcp"},
			{"endpoint", endpoint},
			{"accounting", "tunnel-bytes"},
		},
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign advert: %v", err)
	}
	body, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestBondEndToEnd drives the client path: two discovered peers, a paid
// session on the cheaper one, a paid switch, and a failed payment that rolls
// back to the previous peer.
func TestBondEndToEnd(t *testing.T) {
	peerFor := func(price uint64, credential string) (mptcp_bonding.Peer, *httptest.Server) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				w.Write(e2eAdvert(t, r.Host+":65101", price))
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"allotment": 1048576, "metric": "bytes",
				"credential": credential, "transport": "shadowsocks",
			})
		}))
		peer, err := peerFromAdvertisement(mustEvent(t, e2eAdvert(t, "203.0.113.10:65101", price)))
		if err != nil {
			t.Fatalf("peer: %v", err)
		}
		peer.PaymentEndpoint = srv.URL
		return peer, srv
	}

	cheap, cheapSrv := peerFor(1, "cred-cheap")
	defer cheapSrv.Close()
	expensive, expensiveSrv := peerFor(2, "cred-expensive")
	defer expensiveSrv.Close()

	// A peer whose payment endpoint always fails.
	brokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rejected", http.StatusPaymentRequired)
	}))
	defer brokenSrv.Close()
	broken := cheap
	broken.ID = "broken"
	// Price it above both healthy peers so the selector never chooses it as
	// the initial peer on a tie (the test targets the failed-switch rollback,
	// not a price tie-break).
	broken.PricePerStep = 3
	broken.PaymentEndpoint = brokenSrv.URL

	cfg := &mptcp_bonding.Config{
		Enabled: true,
		Policy:  mptcp_bonding.PolicyAll,
		Peers:   []mptcp_bonding.Peer{cheap, expensive, broken},
		Uplinks: []mptcp_bonding.Uplink{{Interface: "lan1"}, {Interface: "lan2"}},
	}
	payer := &mptcp_bonding.SessionCredentialSource{
		CreateToken: func(context.Context, string, uint64) (string, error) { return "tok", nil },
	}
	applier := &e2eApplier{}
	rehomer := mptcp_bonding.NewRehomer(cfg, e2eProber{}, payer, applier, nil)

	if err := rehomer.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(applier.starts) != 1 || applier.starts[0].ID != cheap.ID || applier.creds[0] != "cred-cheap" {
		t.Fatalf("initial peer = %v / %v", applier.starts, applier.creds)
	}
	if sess, ok := payer.Session(cheap.ID); !ok || sess.Spent != 1 {
		t.Fatalf("cheap session = %+v, %v", sess, ok)
	}

	if err := rehomer.SwitchTo(context.Background(), expensive.ID); err != nil {
		t.Fatalf("SwitchTo expensive: %v", err)
	}
	if applier.starts[len(applier.starts)-1].ID != expensive.ID ||
		applier.creds[len(applier.creds)-1] != "cred-expensive" {
		t.Fatalf("paid switch = %v / %v", applier.starts, applier.creds)
	}

	// A failed payment must leave the previous peer active.
	if err := rehomer.SwitchTo(context.Background(), broken.ID); err == nil {
		t.Fatal("broken payment should fail")
	}
	st := rehomer.Status()
	if st.Current == nil || st.Current.ID != expensive.ID {
		t.Fatalf("rollback failed: %+v", st.Current)
	}
}

func mustEvent(t *testing.T, body []byte) *nostr.Event {
	t.Helper()
	var ev nostr.Event
	if err := json.Unmarshal(body, &ev); err != nil {
		t.Fatalf("event: %v", err)
	}
	return &ev
}
