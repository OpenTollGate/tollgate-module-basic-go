package mptcp_bonding

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// PeerProvider supplies the candidate peers for a tick. A static config is
// the default; a registry can merge static seeds with discovered adverts.
type PeerProvider interface {
	Peers(ctx context.Context) []Peer
}

// DiscoveredPeer is a registry entry with its provenance.
type DiscoveredPeer struct {
	Peer     Peer      `json:"peer"`
	Source   string    `json:"source"`
	LastSeen time.Time `json:"last_seen"`
}

// Registry merges static peers with discovered advertisements.
//
// Dynamic entries expire: a stale advertisement must not keep a dead server in
// the selection set. Static entries never expire. A dynamic entry for the same
// peer as a static one overlays the advertised fields but keeps a static seed
// credential, which is what lets a paid peer keep its legacy fallback.
type Registry struct {
	mu      sync.Mutex
	static  []Peer
	dynamic map[string]DiscoveredPeer
	maxAge  time.Duration
	now     func() time.Time
}

// NewRegistry builds a registry. maxAge <= 0 uses 15 minutes.
func NewRegistry(static []Peer, maxAge time.Duration) *Registry {
	if maxAge <= 0 {
		maxAge = 15 * time.Minute
	}
	return &Registry{
		static:  append([]Peer(nil), static...),
		dynamic: make(map[string]DiscoveredPeer),
		maxAge:  maxAge,
		now:     time.Now,
	}
}

func peerKey(p Peer) string {
	if strings.TrimSpace(p.ID) != "" {
		return p.ID
	}
	return p.Endpoint
}

// Update records or refreshes a discovered peer.
func (r *Registry) Update(p Peer, source string) {
	if r == nil || strings.TrimSpace(p.Endpoint) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.TrimSpace(p.ID) == "" {
		p.ID = p.Endpoint
	}
	r.dynamic[peerKey(p)] = DiscoveredPeer{Peer: p, Source: source, LastSeen: r.now()}
}

// Remove drops a discovered peer.
func (r *Registry) Remove(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.dynamic, id)
}

// Peers returns static plus fresh discovered peers, deduplicated by key.
func (r *Registry) Peers(_ context.Context) []Peer {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	merged := make(map[string]Peer, len(r.static)+len(r.dynamic))
	for _, p := range r.static {
		merged[peerKey(p)] = p
	}
	for key, d := range r.dynamic {
		if !d.LastSeen.IsZero() && now.Sub(d.LastSeen) > r.maxAge {
			delete(r.dynamic, key)
			continue
		}
		if existing, ok := merged[key]; ok {
			merged[key] = overlayPeer(existing, d.Peer)
		} else {
			merged[key] = d.Peer
		}
	}
	out := make([]Peer, 0, len(merged))
	for _, p := range merged {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Snapshot returns the provenance view for status/diagnostics.
func (r *Registry) Snapshot() []DiscoveredPeer {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]DiscoveredPeer, 0, len(r.dynamic))
	for _, d := range r.dynamic {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Peer.ID < out[j].Peer.ID })
	return out
}

// overlayPeer copies the discovered fields over a static seed, but keeps the
// seed credential when the advertisement does not carry one.
func overlayPeer(seed, discovered Peer) Peer {
	out := seed
	if discovered.ID != "" {
		out.ID = discovered.ID
	}
	if discovered.Endpoint != "" {
		out.Endpoint = discovered.Endpoint
	}
	if discovered.Method != "" {
		out.Method = discovered.Method
	}
	if discovered.Mint != "" {
		out.Mint = discovered.Mint
	}
	if discovered.Metric != "" {
		out.Metric = discovered.Metric
	}
	if discovered.PricePerStep != 0 {
		out.PricePerStep = discovered.PricePerStep
	}
	if discovered.StepSize != 0 {
		out.StepSize = discovered.StepSize
	}
	if discovered.MinSteps != 0 {
		out.MinSteps = discovered.MinSteps
	}
	if discovered.PaymentEndpoint != "" {
		out.PaymentEndpoint = discovered.PaymentEndpoint
	}
	if discovered.Transport != "" {
		out.Transport = discovered.Transport
	}
	if discovered.Priority != 0 {
		out.Priority = discovered.Priority
	}
	if out.Credential == "" {
		out.Credential = discovered.Credential
	}
	return out
}

// StaticPeers returns a copy of the seed list.
func (r *Registry) StaticPeers() []Peer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Peer(nil), r.static...)
}

// SetStatic replaces the seed list, e.g. after a config reload.
func (r *Registry) SetStatic(peers []Peer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.static = append([]Peer(nil), peers...)
}

// String is for diagnostics; it never includes a credential.
func (r *Registry) String() string {
	peers := r.Peers(context.Background())
	return fmt.Sprintf("bond peer registry: %d peer(s)", len(peers))
}
