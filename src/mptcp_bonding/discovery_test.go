package mptcp_bonding

import (
	"context"
	"testing"
	"time"
)

func TestRegistryMergesStaticAndDiscovered(t *testing.T) {
	static := Peer{ID: "a", Endpoint: "203.0.113.1:65101", Credential: "seed"}
	reg := NewRegistry([]Peer{static}, time.Minute)
	reg.Update(Peer{ID: "b", Endpoint: "203.0.113.2:65101", Mint: "https://mint", PricePerStep: 1, StepSize: 1 << 20}, "nostr")
	peers := reg.Peers(context.Background())
	if len(peers) != 2 {
		t.Fatalf("peers = %v", peers)
	}
	if peers[0].ID != "a" || peers[1].ID != "b" {
		t.Fatalf("unexpected order/ids: %v", peers)
	}
}

func TestRegistryExpiresDiscoveredPeers(t *testing.T) {
	now := time.Now()
	reg := NewRegistry(nil, time.Minute)
	reg.now = func() time.Time { return now }
	reg.Update(Peer{ID: "a", Endpoint: "203.0.113.1:65101"}, "nostr")
	if len(reg.Peers(context.Background())) != 1 {
		t.Fatal("fresh peer should be present")
	}
	reg.now = func() time.Time { return now.Add(2 * time.Minute) }
	if got := reg.Peers(context.Background()); len(got) != 0 {
		t.Fatalf("stale peer should expire, got %v", got)
	}
}

func TestRegistryOverlayKeepsSeedCredential(t *testing.T) {
	static := Peer{ID: "a", Endpoint: "203.0.113.1:65101", Credential: "seed", Priority: 5}
	reg := NewRegistry([]Peer{static}, time.Minute)
	reg.Update(Peer{ID: "a", Endpoint: "203.0.113.1:65101", Mint: "https://mint", PricePerStep: 2, StepSize: 1 << 20}, "nostr")
	peers := reg.Peers(context.Background())
	if len(peers) != 1 {
		t.Fatalf("dedupe failed: %v", peers)
	}
	p := peers[0]
	if p.Credential != "seed" {
		t.Errorf("seed credential lost: %q", p.Credential)
	}
	if p.PricePerStep != 2 || p.Mint != "https://mint" {
		t.Errorf("advertised fields not overlaid: %+v", p)
	}
	if p.Priority != 5 {
		t.Errorf("operator priority lost: %d", p.Priority)
	}
}

func TestRehomerUsesPeerProvider(t *testing.T) {
	cfg := rehomeConfig() // static peers a and b
	reg := NewRegistry(nil, time.Minute)
	reg.Update(Peer{ID: "discovered", Endpoint: "203.0.113.9:65101", Method: DefaultMethod}, "nostr")
	applier := &recordApplier{}
	r := newTestRehomer(cfg, &fakeProber{}, &fakeCreds{}, applier)
	r.SetPeerProvider(reg)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(applier.starts) != 1 || applier.starts[0].ID != "discovered" {
		t.Fatalf("rehomer did not use the provider: %v", applier.starts)
	}
}
