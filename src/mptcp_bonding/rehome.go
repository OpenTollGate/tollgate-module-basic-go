package mptcp_bonding

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Status is the observable state of the rehomer. It contains no secrets.
type Status struct {
	Enabled           bool         `json:"enabled"`
	Current           *Peer        `json:"current,omitempty"`
	Health            Health       `json:"health"`
	LastSwitch        time.Time    `json:"last_switch,omitempty"`
	LastReason        SwitchReason `json:"last_reason,omitempty"`
	SwitchesLastHour  int          `json:"switches_last_hour"`
	CandidateFailures []string     `json:"candidate_failures,omitempty"`
}

// Rehomer keeps the active bond peer on a working candidate.
//
// It is deliberately a new-session rehomer: MPTCP cannot migrate a live
// connection to a different server, so a switch is stop → start. The operator
// confirmed that new sessions are acceptable.
type Rehomer struct {
	mu      sync.Mutex
	cfg     *Config
	policy  RehomePolicy
	prober  Prober
	creds   CredentialSource
	applier TransportApplier
	peers   PeerProvider
	logger  Logger
	now     func() time.Time

	current           *Peer
	currentHealth     Health
	currentCredential string
	lastSwitch        time.Time
	lastReason        SwitchReason
	history           []time.Time
	failures          map[string]Health
}

// NewRehomer wires the decision logic to injected I/O.
func NewRehomer(cfg *Config, prober Prober, creds CredentialSource, applier TransportApplier, logger Logger) *Rehomer {
	if logger == nil {
		logger = DefaultLogger()
	}
	if prober == nil {
		prober = TCPProber{}
	}
	if creds == nil {
		creds = StaticCredentials{}
	}
	return &Rehomer{
		cfg:      cfg,
		policy:   cfg.RehomePolicy(),
		prober:   prober,
		creds:    creds,
		applier:  applier,
		logger:   logger,
		now:      time.Now,
		failures: make(map[string]Health),
	}
}

// SetPeerProvider swaps the candidate source. A nil provider keeps the static
// config list.
func (r *Rehomer) SetPeerProvider(p PeerProvider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.peers = p
}

func (r *Rehomer) effectivePeers(ctx context.Context) []Peer {
	if r.peers != nil {
		return r.peers.Peers(ctx)
	}
	if r.cfg == nil {
		return nil
	}
	return r.cfg.EffectivePeers()
}

// Start selects and starts the first peer.
func (r *Rehomer) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.startLocked(ctx)
}

func (r *Rehomer) startLocked(ctx context.Context) error {
	if r.cfg == nil || !r.cfg.Enabled {
		return nil
	}
	peers := r.effectivePeers(ctx)
	if len(peers) == 0 {
		return fmt.Errorf("mptcp_bonding: bond enabled with no peers")
	}
	candidates := make([]Candidate, 0, len(peers))
	for _, p := range peers {
		candidates = append(candidates, CandidateFor(p, r.healthFor(p.ID)))
	}
	decision, ok := Select(nil, candidates, time.Time{}, 0, r.now(), r.policy)
	if !ok {
		return fmt.Errorf("mptcp_bonding: no eligible peer")
	}
	return r.switchLocked(ctx, decision.Peer, ReasonInitial)
}

// Run ticks until ctx is cancelled.
func (r *Rehomer) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := r.Tick(ctx); err != nil {
				r.logger.Errorf("bond rehome tick failed: %v", err)
			}
		}
	}
}

// Tick probes the current peer and switches if the policy says so.
func (r *Rehomer) Tick(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cfg == nil || !r.cfg.Enabled {
		return nil
	}
	if r.current == nil {
		return r.startLocked(ctx)
	}

	health := r.prober.Probe(ctx, *r.current)
	if health.Up {
		health.ConsecutiveFailures = 0
		delete(r.failures, r.current.ID)
	} else {
		health.ConsecutiveFailures = r.currentHealth.ConsecutiveFailures + 1
		r.failures[r.current.ID] = health
	}
	r.currentHealth = health

	peers := r.effectivePeers(ctx)
	candidates := make([]Candidate, 0, len(peers))
	for _, p := range peers {
		candidates = append(candidates, CandidateFor(p, r.healthFor(p.ID)))
	}
	decision, ok := Select(r.current, candidates, r.lastSwitch, r.switchesLastHourLocked(), r.now(), r.policy)
	if !ok || !decision.Changed {
		return nil
	}
	if err := r.switchLocked(ctx, decision.Peer, decision.Reason); err != nil {
		return err
	}
	return nil
}

// SwitchTo forces a peer by ID. It is the manual escape hatch.
func (r *Rehomer) SwitchTo(ctx context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cfg == nil || !r.cfg.Enabled {
		return fmt.Errorf("mptcp_bonding: bond is disabled")
	}
	for _, p := range r.effectivePeers(ctx) {
		if p.ID == id {
			return r.switchLocked(ctx, p, ReasonManual)
		}
	}
	return fmt.Errorf("mptcp_bonding: unknown peer %q", id)
}

// Status returns a copy of the current state.
func (r *Rehomer) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := Status{
		LastSwitch:       r.lastSwitch,
		LastReason:       r.lastReason,
		SwitchesLastHour: r.switchesLastHourLocked(),
	}
	if r.cfg != nil {
		s.Enabled = r.cfg.Enabled
	}
	if r.current != nil {
		p := *r.current
		s.Current = &p
	}
	s.Health = r.currentHealth
	for id := range r.failures {
		s.CandidateFailures = append(s.CandidateFailures, id)
	}
	return s
}

// switchLocked performs stop → start → probe, with rollback to the previous
// peer when the new one does not come up.
func (r *Rehomer) switchLocked(ctx context.Context, next Peer, reason SwitchReason) error {
	credential, err := r.creds.Credential(ctx, next)
	if err != nil {
		r.failures[next.ID] = Health{Up: false, CheckedAt: r.now(), ConsecutiveFailures: r.policy.FailureThreshold}
		return fmt.Errorf("mptcp_bonding: credential for %q: %w", next.ID, err)
	}
	if sp, ok := r.creds.(SessionProvider); ok {
		if sess, ok := sp.Session(next.ID); ok {
			if sess.Endpoint != "" {
				next.Endpoint = sess.Endpoint
			}
			if sess.Method != "" {
				next.Method = sess.Method
			}
		}
	}

	oldPeer := r.current
	oldCredential := r.currentCredential
	oldHealth := r.currentHealth

	if oldPeer != nil {
		if err := r.applier.Stop(ctx); err != nil {
			return fmt.Errorf("mptcp_bonding: stop %q: %w", oldPeer.ID, err)
		}
	}
	if err := r.applier.Start(ctx, next, credential); err != nil {
		r.failures[next.ID] = Health{Up: false, CheckedAt: r.now(), ConsecutiveFailures: r.policy.FailureThreshold}
		if oldPeer != nil {
			if restoreErr := r.applier.Start(ctx, *oldPeer, oldCredential); restoreErr != nil {
				return fmt.Errorf("mptcp_bonding: start %q failed (%v) and restore %q failed: %w", next.ID, err, oldPeer.ID, restoreErr)
			}
			r.currentHealth = oldHealth
		}
		return fmt.Errorf("mptcp_bonding: start %q: %w", next.ID, err)
	}

	health := r.prober.Probe(ctx, next)
	now := r.now()
	if !health.Up {
		health.CheckedAt = now
		health.ConsecutiveFailures = 1
		r.failures[next.ID] = health
		_ = r.applier.Stop(ctx)
		if oldPeer == nil {
			return fmt.Errorf("mptcp_bonding: peer %q did not come up", next.ID)
		}
		if err := r.applier.Start(ctx, *oldPeer, oldCredential); err != nil {
			return fmt.Errorf("mptcp_bonding: peer %q failed and restore %q failed: %w", next.ID, oldPeer.ID, err)
		}
		r.currentHealth = oldHealth
		r.logger.Warnf("bond: peer %q did not come up; kept %q", next.ID, oldPeer.ID)
		return nil
	}

	health.ConsecutiveFailures = 0
	delete(r.failures, next.ID)
	prevID := ""
	if oldPeer != nil {
		prevID = oldPeer.ID
	}
	r.current = &next
	r.currentHealth = health
	r.currentCredential = credential
	r.lastSwitch = now
	r.lastReason = reason
	r.history = append(r.history, now)
	r.trimHistoryLocked(now)
	r.logger.Infof("bond: active peer %q (was %q, reason %s)", next.ID, prevID, reason)
	return nil
}

func (r *Rehomer) healthFor(id string) Health {
	if r.current != nil && r.current.ID == id {
		return r.currentHealth
	}
	if h, ok := r.failures[id]; ok {
		// A transient failure must not exclude a peer forever. After the retry
		// window it is eligible again and the next switch attempt re-probes it.
		if r.now().Sub(h.CheckedAt) < 30*time.Minute {
			return h
		}
		delete(r.failures, id)
	}
	return Health{}
}

func (r *Rehomer) switchesLastHourLocked() int {
	cutoff := r.now().Add(-time.Hour)
	n := 0
	for _, t := range r.history {
		if t.After(cutoff) {
			n++
		}
	}
	return n
}

func (r *Rehomer) trimHistoryLocked(now time.Time) {
	cutoff := now.Add(-time.Hour)
	kept := r.history[:0]
	for _, t := range r.history {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	r.history = kept
}
