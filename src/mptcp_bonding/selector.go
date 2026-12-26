package mptcp_bonding

import (
	"sort"
	"time"
)

// Health is the last known probe result for one peer.
//
// CheckedAt zero means "never probed". An unprobed peer is eligible for the
// initial selection; otherwise a router with no measurements could never come
// up.
type Health struct {
	Up                  bool
	RTTMs               float64
	LossPct             float64
	ConsecutiveFailures int
	CheckedAt           time.Time
}

// Candidate is a peer plus the measurements used to rank it.
type Candidate struct {
	Peer        Peer
	Health      Health
	PricePerGiB float64
	PriceKnown  bool
}

// RehomePolicy is the anti-flap policy. Zero fields inherit defaults from
// Config.RehomePolicy().
type RehomePolicy struct {
	FailureThreshold   int
	MaxLossPct         float64
	MaxRTTMs           float64
	HysteresisPct      float64
	Cooldown           time.Duration
	MaxSwitchesPerHour int
}

// SwitchReason explains why the active peer is what it is.
type SwitchReason string

const (
	ReasonInitial       SwitchReason = "initial"
	ReasonCurrentFailed SwitchReason = "current_failed"
	ReasonCheaper       SwitchReason = "cheaper_peer"
	ReasonManual        SwitchReason = "manual"
	ReasonHealthy       SwitchReason = "keep_current"
	ReasonNoCandidate   SwitchReason = "no_candidate"
)

// Decision is the selector's output.
type Decision struct {
	Peer    Peer
	Reason  SwitchReason
	Changed bool
}

// PricePerGiB normalises a peer's advertised price to sats/GiB.
//
// Only byte-metered peers are comparable. A millisecond-metered peer (or one
// without price + step size) is still selectable by priority and health, but
// the cost ranking does not pretend it can compare the two units.
func (p Peer) PricePerGiB() (float64, bool) {
	if p.PricePerStep == 0 || p.StepSize == 0 {
		return 0, false
	}
	if p.Metric != "bytes" {
		return 0, false
	}
	return float64(p.PricePerStep) * float64(uint64(1)<<30) / float64(p.StepSize), true
}

// CandidateFor builds a Candidate and fills the price fields.
func CandidateFor(p Peer, h Health) Candidate {
	price, ok := p.PricePerGiB()
	return Candidate{Peer: p, Health: h, PricePerGiB: price, PriceKnown: ok}
}

// RehomePolicy returns the effective policy, applying the documented defaults.
func (c *Config) RehomePolicy() RehomePolicy {
	p := RehomePolicy{
		FailureThreshold:   3,
		MaxLossPct:         20,
		HysteresisPct:      15,
		Cooldown:           10 * time.Minute,
		MaxSwitchesPerHour: 4,
	}
	if c == nil {
		return p
	}
	if c.FailureThreshold > 0 {
		p.FailureThreshold = c.FailureThreshold
	}
	if c.MaxLossPct > 0 {
		p.MaxLossPct = c.MaxLossPct
	}
	if c.MaxRTTMs > 0 {
		p.MaxRTTMs = c.MaxRTTMs
	}
	if c.HysteresisPct > 0 {
		p.HysteresisPct = c.HysteresisPct
	}
	if c.SwitchCooldown > 0 {
		p.Cooldown = time.Duration(c.SwitchCooldown) * time.Second
	}
	if c.MaxSwitchesPerHour > 0 {
		p.MaxSwitchesPerHour = c.MaxSwitchesPerHour
	}
	return p
}

func (h Health) eligible(p RehomePolicy) bool {
	if h.CheckedAt.IsZero() {
		return true
	}
	failures := h.ConsecutiveFailures
	if failures == 0 && !h.Up {
		// An explicit down result with no counter still counts as one failure;
		// the threshold is what tolerates a transient.
		failures = 1
	}
	if failures >= p.FailureThreshold {
		return false
	}
	if h.Up {
		if p.MaxLossPct > 0 && h.LossPct > p.MaxLossPct {
			return false
		}
		if p.MaxRTTMs > 0 && h.RTTMs > p.MaxRTTMs {
			return false
		}
	}
	return true
}

// better orders candidates: operator priority first, then known price, then
// price, then health, then a stable ID tie-break.
func better(a, b Candidate) bool {
	if a.Peer.Priority != b.Peer.Priority {
		return a.Peer.Priority > b.Peer.Priority
	}
	if a.PriceKnown != b.PriceKnown {
		return a.PriceKnown
	}
	if a.PriceKnown && a.PricePerGiB != b.PricePerGiB {
		return a.PricePerGiB < b.PricePerGiB
	}
	if a.Health.Up != b.Health.Up {
		return a.Health.Up
	}
	if a.Health.RTTMs != b.Health.RTTMs {
		return a.Health.RTTMs < b.Health.RTTMs
	}
	if a.Health.LossPct != b.Health.LossPct {
		return a.Health.LossPct < b.Health.LossPct
	}
	return a.Peer.ID < b.Peer.ID
}

// meaningfullyBetter decides whether a switch is worth the churn. A healthy
// current peer stays unless the candidate is cheaper by the hysteresis
// percentage, has a strictly higher operator priority, or is materially
// healthier.
func meaningfullyBetter(best, cur Candidate, p RehomePolicy) bool {
	if best.Peer.Priority > cur.Peer.Priority {
		return true
	}
	if best.PriceKnown && !cur.PriceKnown {
		return true
	}
	if best.PriceKnown && cur.PriceKnown {
		threshold := cur.PricePerGiB * (1 - p.HysteresisPct/100)
		if best.PricePerGiB <= threshold {
			return true
		}
	}
	if !best.Health.CheckedAt.IsZero() && !cur.Health.CheckedAt.IsZero() {
		if cur.Health.RTTMs > 0 && best.Health.RTTMs > 0 &&
			best.Health.RTTMs <= cur.Health.RTTMs*(1-p.HysteresisPct/100) {
			return true
		}
		if best.Health.LossPct+p.HysteresisPct <= cur.Health.LossPct {
			return true
		}
	}
	return false
}

// Select decides which peer should be active.
//
// A failed current peer is replaced even when the cooldown or hourly cap would
// otherwise block a discretionary switch: staying on a dead peer is not a
// safe anti-flap policy. The cap applies to discretionary moves only.
func Select(
	current *Peer,
	candidates []Candidate,
	lastSwitch time.Time,
	switchesLastHour int,
	now time.Time,
	p RehomePolicy,
) (Decision, bool) {
	if len(candidates) == 0 {
		if current != nil {
			return Decision{Peer: *current, Reason: ReasonNoCandidate}, false
		}
		return Decision{Reason: ReasonNoCandidate}, false
	}

	sorted := make([]Candidate, len(candidates))
	copy(sorted, candidates)
	sort.SliceStable(sorted, func(i, j int) bool { return better(sorted[i], sorted[j]) })

	bestIdx := -1
	for i := range sorted {
		if sorted[i].Health.eligible(p) {
			bestIdx = i
			break
		}
	}

	var cur *Candidate
	if current != nil {
		for i := range sorted {
			if sorted[i].Peer.ID == current.ID {
				cur = &sorted[i]
				break
			}
		}
	}

	if cur == nil {
		if bestIdx < 0 {
			return Decision{Reason: ReasonNoCandidate}, false
		}
		return Decision{Peer: sorted[bestIdx].Peer, Reason: ReasonInitial, Changed: true}, true
	}

	keep := Decision{Peer: cur.Peer, Reason: ReasonHealthy, Changed: false}

	if !cur.Health.eligible(p) {
		if bestIdx < 0 || sorted[bestIdx].Peer.ID == cur.Peer.ID {
			return keep, false
		}
		return Decision{Peer: sorted[bestIdx].Peer, Reason: ReasonCurrentFailed, Changed: true}, true
	}

	if !lastSwitch.IsZero() && p.Cooldown > 0 && now.Sub(lastSwitch) < p.Cooldown {
		return keep, false
	}
	if p.MaxSwitchesPerHour > 0 && switchesLastHour >= p.MaxSwitchesPerHour {
		return keep, false
	}
	if bestIdx < 0 || sorted[bestIdx].Peer.ID == cur.Peer.ID {
		return keep, false
	}
	if meaningfullyBetter(sorted[bestIdx], *cur, p) {
		return Decision{Peer: sorted[bestIdx].Peer, Reason: ReasonCheaper, Changed: true}, true
	}
	return keep, false
}
