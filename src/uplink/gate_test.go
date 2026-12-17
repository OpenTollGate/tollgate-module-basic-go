package uplink

import (
	"sync"
	"testing"
	"time"
)

func TestGateDeniesBeforeEvaluation(t *testing.T) {
	g := NewGate(func() time.Time { return t0 })
	if ok, why := g.MaySell(); ok {
		t.Fatalf("uninitialised gate allowed a sale (%s)", why)
	}
	if _, has := g.LastNotice(); has {
		t.Fatal("uninitialised gate produced a notice")
	}
}

func TestGateFlipsOnEvidence(t *testing.T) {
	g := NewGate(func() time.Time { return t0 })
	req := Required{"https-payload"}

	// Nothing measured: deny, with an unknown-delivery notice.
	if v := g.Evaluate(Snapshot{SchemaVersion: 1}, req); v.Allowed {
		t.Fatal("empty snapshot allowed")
	}
	n, has := g.LastNotice()
	if !has || n.Code != "upstream-unknown" {
		t.Fatalf("notice = %+v has=%v", n, has)
	}
	if n.Severity != "error" {
		t.Fatalf("severity = %q", n.Severity)
	}

	// Fresh carrying evidence: allow, and no notice is retained for a sale.
	if v := g.Evaluate(Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("https-payload", t0, time.Minute, 512)}}, req); !v.Allowed {
		t.Fatalf("healthy snapshot denied: %+v", v)
	}
	if _, has := g.LastNotice(); has {
		t.Fatal("notice retained after the gate allowed")
	}
	if ok, _ := g.MaySell(); !ok {
		t.Fatal("MaySell disagrees with Evaluate")
	}
}

// The gate must flip back to deny as evidence ages, without new input.
func TestGateDeniesWhenEvidenceAgesOut(t *testing.T) {
	now := t0
	g := NewGate(func() time.Time { return now })
	req := Required{"https-payload"}
	snap := Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("https-payload", t0, 30*time.Second, 512)}}

	if v := g.Evaluate(snap, req); !v.Allowed {
		t.Fatalf("fresh evidence denied: %+v", v)
	}
	now = t0.Add(31 * time.Second)
	// Re-evaluating the same document at a later time must deny.
	if v := g.Evaluate(snap, req); v.Allowed {
		t.Fatal("aged evidence still allowed a sale")
	}
	if ok, why := g.MaySell(); ok || why != "evidence-stale" {
		t.Fatalf("MaySell = %v/%q", ok, why)
	}
}

// A notice must never be the thing that blocks a sale: the verdict is.
func TestNoticeIsAnOutputNotTheMechanism(t *testing.T) {
	for _, reason := range []string{"not-carrying", "evidence-stale", "evidence-unknown", "no-required-probes", "conflicting-evidence", "purchase-outcome-unknown"} {
		n, ok := NoticeFor(Verdict{Reason: reason}, t0)
		if !ok {
			t.Fatalf("no notice for %q", reason)
		}
		if n.Code == "" || n.Message == "" {
			t.Fatalf("incomplete notice for %q: %+v", reason, n)
		}
		if n.At.IsZero() {
			t.Fatalf("notice for %q has no timestamp", reason)
		}
	}
	// An allowed verdict produces no notice at all.
	if _, ok := NoticeFor(Verdict{Allowed: true, Reason: "carrying"}, t0); ok {
		t.Fatal("allowed verdict produced a notice")
	}
}

func TestGateConcurrentReadsSeeConsistentState(t *testing.T) {
	g := NewGate(func() time.Time { return t0 })
	req := Required{"https-payload"}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			snap := Snapshot{SchemaVersion: 1}
			if i%2 == 0 {
				snap.Evidence = []Evidence{carrying("https-payload", t0, time.Minute, 512)}
			}
			for n := 0; n < 50; n++ {
				g.Evaluate(snap, req)
				ok, why := g.MaySell()
				// Whatever the interleaving, a denial must carry a reason and
				// an allowance must not.
				if ok && why != "carrying" {
					t.Errorf("allowed with reason %q", why)
				}
				if !ok && why == "" {
					t.Error("denied with no reason")
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestGateExplainMentionsReason(t *testing.T) {
	g := NewGate(func() time.Time { return t0 })
	g.Evaluate(Snapshot{SchemaVersion: 1}, Required{"https-payload"})
	if s := g.Explain(); len(s) == 0 || s[:7] != "denied " {
		t.Fatalf("explain = %q", s)
	}
}
