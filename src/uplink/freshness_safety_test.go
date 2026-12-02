package uplink

import (
	"testing"
	"time"
)

func TestFreshnessRejectsFutureAndOverflow(t *testing.T) {
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		observed time.Time
		ttl      int64
	}{
		{"future observation", now.Add(time.Second), 30000},
		{"overflow wraps positive", now, 18446744073710},
		{"maximum integer", now, 9223372036854775807},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := baseEnvelope(now)
			e.ObservedAt = tc.observed.Format(time.RFC3339Nano)
			e.ValidForMS = tc.ttl
			if e.Freshness(now).Valid() {
				t.Fatal("unsafe timestamp or duration accepted as fresh")
			}
		})
	}
}
