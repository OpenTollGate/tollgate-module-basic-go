package mptcp_bonding

import (
	"testing"
	"time"
)

func up(rtt float64) Health {
	return Health{Up: true, RTTMs: rtt, CheckedAt: time.Now()}
}

func down() Health {
	return Health{Up: false, CheckedAt: time.Now(), ConsecutiveFailures: 3}
}

func testPolicy() RehomePolicy {
	return RehomePolicy{
		FailureThreshold:   3,
		MaxLossPct:         20,
		HysteresisPct:      15,
		Cooldown:           10 * time.Minute,
		MaxSwitchesPerHour: 4,
	}
}

func peer(id string, price uint64, priority int) Peer {
	return Peer{ID: id, Endpoint: "203.0.113.1:65101", Metric: "bytes",
		PricePerStep: price, StepSize: 1 << 20, Priority: priority}
}

func TestSelectInitialCheapest(t *testing.T) {
	now := time.Now()
	cands := []Candidate{
		CandidateFor(peer("a", 2, 0), up(10)),
		CandidateFor(peer("b", 1, 0), up(20)),
	}
	d, ok := Select(nil, cands, time.Time{}, 0, now, testPolicy())
	if !ok || !d.Changed || d.Peer.ID != "b" || d.Reason != ReasonInitial {
		t.Fatalf("decision = %+v, ok=%v; want b/initial", d, ok)
	}
}

func TestSelectPriorityBeatsPrice(t *testing.T) {
	now := time.Now()
	cands := []Candidate{
		CandidateFor(peer("a", 2, 10), up(50)),
		CandidateFor(peer("b", 1, 0), up(10)),
	}
	d, _ := Select(nil, cands, time.Time{}, 0, now, testPolicy())
	if d.Peer.ID != "a" {
		t.Fatalf("priority peer lost: %+v", d)
	}
}

func TestSelectKeepsCurrentWithinHysteresis(t *testing.T) {
	now := time.Now()
	cur := peer("a", 100, 0)
	cands := []Candidate{
		CandidateFor(cur, up(20)),
		CandidateFor(peer("b", 90, 0), up(20)), // 10% cheaper, below 15%
	}
	d, _ := Select(&cur, cands, now.Add(-20*time.Minute), 0, now, testPolicy())
	if d.Changed || d.Peer.ID != "a" {
		t.Fatalf("current should stay: %+v", d)
	}
}

func TestSelectSwitchesBeyondHysteresis(t *testing.T) {
	now := time.Now()
	cur := peer("a", 100, 0)
	cands := []Candidate{
		CandidateFor(cur, up(20)),
		CandidateFor(peer("b", 80, 0), up(20)), // 20% cheaper
	}
	d, _ := Select(&cur, cands, now.Add(-20*time.Minute), 0, now, testPolicy())
	if !d.Changed || d.Peer.ID != "b" || d.Reason != ReasonCheaper {
		t.Fatalf("expected a cheaper switch: %+v", d)
	}
}

func TestSelectFailedCurrentSwitchesDespiteCooldown(t *testing.T) {
	now := time.Now()
	cur := peer("a", 1, 0)
	cands := []Candidate{
		CandidateFor(cur, down()),
		CandidateFor(peer("b", 2, 0), up(15)),
	}
	d, _ := Select(&cur, cands, now, 99, now, testPolicy())
	if !d.Changed || d.Peer.ID != "b" || d.Reason != ReasonCurrentFailed {
		t.Fatalf("a failed current peer must be replaced: %+v", d)
	}
}

func TestSelectCooldownBlocksDiscretionary(t *testing.T) {
	now := time.Now()
	cur := peer("a", 100, 0)
	cands := []Candidate{
		CandidateFor(cur, up(20)),
		CandidateFor(peer("b", 1, 0), up(10)),
	}
	d, _ := Select(&cur, cands, now.Add(-time.Minute), 0, now, testPolicy())
	if d.Changed {
		t.Fatalf("cooldown should block: %+v", d)
	}
}

func TestSelectMaxSwitchesBlocksDiscretionary(t *testing.T) {
	now := time.Now()
	cur := peer("a", 100, 0)
	cands := []Candidate{
		CandidateFor(cur, up(20)),
		CandidateFor(peer("b", 1, 0), up(10)),
	}
	d, _ := Select(&cur, cands, now.Add(-time.Hour), 4, now, testPolicy())
	if d.Changed {
		t.Fatalf("hourly cap should block: %+v", d)
	}
}

func TestSelectNoCandidates(t *testing.T) {
	if _, ok := Select(nil, nil, time.Time{}, 0, time.Now(), testPolicy()); ok {
		t.Fatal("no candidates must not produce a decision")
	}
}

func TestSelectUnprobedPeerIsEligibleForInitial(t *testing.T) {
	cands := []Candidate{CandidateFor(peer("a", 1, 0), Health{})}
	d, ok := Select(nil, cands, time.Time{}, 0, time.Now(), testPolicy())
	if !ok || d.Peer.ID != "a" {
		t.Fatalf("unprobed peer should be selectable initially: %+v ok=%v", d, ok)
	}
}

func TestSelectBothFailedKeepsCurrent(t *testing.T) {
	now := time.Now()
	cur := peer("a", 1, 0)
	cands := []Candidate{
		CandidateFor(cur, down()),
		CandidateFor(peer("b", 2, 0), down()),
	}
	d, _ := Select(&cur, cands, now.Add(-time.Hour), 0, now, testPolicy())
	if d.Changed {
		t.Fatalf("no healthy candidate; keep current: %+v", d)
	}
}

func TestHealthEligibility(t *testing.T) {
	p := testPolicy()
	if !(Health{}).eligible(p) {
		t.Error("unprobed must be eligible")
	}
	if (Health{Up: false, CheckedAt: time.Now(), ConsecutiveFailures: 3}).eligible(p) {
		t.Error("failure threshold must be ineligible")
	}
	if !(Health{Up: false, CheckedAt: time.Now(), ConsecutiveFailures: 1}).eligible(p) {
		t.Error("a single failure must be tolerated below the threshold")
	}
	if (Health{Up: true, CheckedAt: time.Now(), LossPct: 50}).eligible(p) {
		t.Error("loss above the bound must be ineligible")
	}
}
