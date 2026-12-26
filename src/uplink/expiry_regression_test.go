package uplink

import (
	"testing"
	"time"
)

func TestMaySellExpiresWithoutEvaluate(t *testing.T) {
	now := t0
	g := NewGate(func() time.Time { return now })
	g.Evaluate(Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("payload", now, time.Second, 512)}}, Required{"payload"})
	if ok, _ := g.MaySell(); !ok {
		t.Fatal("fresh evidence denied")
	}
	now = now.Add(2 * time.Second)
	if ok, why := g.MaySell(); ok || why != "evidence-stale" {
		t.Fatalf("expired evidence: allowed=%v reason=%s", ok, why)
	}
}
