package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/mptcp_bonding"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollgate_protocol"
	"github.com/nbd-wtf/go-nostr"
)

func bondingEvent(t *testing.T) *nostr.Event {
	t.Helper()
	sk := nostr.GeneratePrivateKey()
	ev := &nostr.Event{
		Kind:      tollgate_protocol.TollGateAdvertisementKind,
		CreatedAt: nostr.Now(),
		Tags: nostr.Tags{
			{"metric", "bytes"},
			{"step_size", "1048576"},
			{"price_per_step", "cashu", "2", "sat", "https://mint.example", "3"},
			{"capability", "bonding"},
			{"bonding", "mptcp"},
			{"endpoint", "203.0.113.10:65101"},
			{"accounting", "tunnel-bytes"},
		},
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return ev
}

func TestPeerFromBondingAdvertisement(t *testing.T) {
	ev := bondingEvent(t)
	p, err := peerFromAdvertisement(ev)
	if err != nil {
		t.Fatalf("peerFromAdvertisement: %v", err)
	}
	if p.ID != ev.PubKey {
		t.Errorf("ID = %q, want pubkey %q", p.ID, ev.PubKey)
	}
	if p.Endpoint != "203.0.113.10:65101" {
		t.Errorf("Endpoint = %q", p.Endpoint)
	}
	if p.Mint != "https://mint.example" || p.PricePerStep != 2 || p.StepSize != 1048576 || p.MinSteps != 3 {
		t.Errorf("pricing = %+v", p)
	}
	if p.PaymentEndpoint != "http://203.0.113.10:2121/" {
		t.Errorf("PaymentEndpoint = %q", p.PaymentEndpoint)
	}
	if p.Transport != mptcp_bonding.TransportProxyTerminated {
		t.Errorf("Transport = %q", p.Transport)
	}
}

func TestPeerFromAdvertisementRejectsNonBonding(t *testing.T) {
	sk := nostr.GeneratePrivateKey()
	ev := &nostr.Event{
		Kind:      10021,
		CreatedAt: nostr.Now(),
		Tags: nostr.Tags{
			{"metric", "bytes"},
			{"step_size", "1048576"},
			{"price_per_step", "cashu", "2", "sat", "https://mint.example", "1"},
		},
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatal(err)
	}
	if _, err := peerFromAdvertisement(ev); err == nil {
		t.Fatal("an ordinary advertisement must not be treated as a bonding peer")
	}
}

func TestHTTPAdvertFetcherValidatesSignature(t *testing.T) {
	ev := bondingEvent(t)
	body, err := jsonAdvertisement(ev)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	}))
	defer srv.Close()

	fetcher := httpAdvertFetcher{URL: srv.URL}
	got, err := fetcher.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got.ID != ev.ID {
		t.Fatalf("event id = %q, want %q", got.ID, ev.ID)
	}

	ev.Content = "tampered"
	bad, _ := jsonAdvertisement(ev)
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(bad)
	}))
	defer srv2.Close()
	if _, err := (httpAdvertFetcher{URL: srv2.URL}).Fetch(context.Background()); err == nil {
		t.Fatal("a tampered advertisement must be rejected")
	}
}

func TestPollAdvertUpdatesRegistry(t *testing.T) {
	ev := bondingEvent(t)
	body, _ := jsonAdvertisement(ev)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	}))
	defer srv.Close()

	reg := mptcp_bonding.NewRegistry(nil, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go pollAdvert(ctx, srv.URL, time.Hour, reg)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(reg.Peers(context.Background())) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("pollAdvert did not publish the peer")
}

func TestPaymentEndpointForIPv6(t *testing.T) {
	if got := paymentEndpointFor("[2001:db8::1]:65101"); got != "http://[2001:db8::1]:2121/" {
		t.Fatalf("IPv6 endpoint = %q", got)
	}
}

func jsonAdvertisement(ev *nostr.Event) ([]byte, error) {
	return json.Marshal(ev)
}
