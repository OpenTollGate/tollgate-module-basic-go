package uplink

import (
	"testing"
	"time"
)

func TestGateRefusesUnsupportedSchemaEvenWithoutParse(t *testing.T) {
	for _, version := range []int{0, -1, SchemaVersion + 1} {
		g := NewGate(func() time.Time { return t0 })
		s := Snapshot{SchemaVersion: version, Evidence: []Evidence{carrying("payload", t0, time.Minute, 512)}}
		if v := g.Evaluate(s, Required{"payload"}); v.Allowed {
			t.Fatalf("version %d allowed by Evaluate", version)
		}
		if ok, _ := g.MaySell(); ok {
			t.Fatalf("version %d allowed by MaySell", version)
		}
	}
}
