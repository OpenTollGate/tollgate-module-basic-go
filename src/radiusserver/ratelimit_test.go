package radiusserver

import (
	"sync"
	"testing"
	"time"
)

func TestLimiterBurstThenExhaustion(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := NewLimiter(10, 2, 8)
	l.now = func() time.Time { return now }

	// Two tokens in the bucket: two allowed, the third refused.
	if !l.Allow("nas-a") || !l.Allow("nas-a") {
		t.Fatal("the burst was not available")
	}
	if l.Allow("nas-a") {
		t.Fatal("the third immediate request was not limited")
	}
	// Another source has its own bucket.
	if !l.Allow("nas-b") {
		t.Fatal("one source's exhaustion affected another source")
	}
	// 100 ms at 10/s refills one token.
	now = now.Add(100 * time.Millisecond)
	if !l.Allow("nas-a") {
		t.Fatal("the bucket did not refill with elapsed time")
	}
}

func TestLimiterRefillIsClampedToBurst(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := NewLimiter(1000, 3, 8)
	l.now = func() time.Time { return now }
	l.Allow("nas-a")

	// A long idle period must not accumulate more than the burst.
	now = now.Add(time.Hour)
	allowed := 0
	for i := 0; i < 10; i++ {
		if l.Allow("nas-a") {
			allowed++
		}
	}
	if allowed != 3 {
		t.Fatalf("allowed %d after an hour idle, want the burst of 3", allowed)
	}
}

func TestLimiterEvictsLeastRecentlySeenAtCapacity(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := NewLimiter(0.001, 1, 2)
	l.now = func() time.Time { return now }

	l.Allow("nas-a")
	now = now.Add(time.Second)
	l.Allow("nas-b") // nas-b is now the most recently seen
	now = now.Add(time.Second)
	l.Allow("nas-c") // capacity 2: nas-a (oldest) is evicted

	if _, ok := l.buckets["nas-a"]; ok {
		t.Fatal("the least-recently-seen source was not evicted")
	}
	if _, ok := l.buckets["nas-b"]; !ok {
		t.Fatal("the limiter evicted a recently-seen source instead of the oldest")
	}
	if len(l.buckets) != 2 {
		t.Fatalf("map holds %d sources, want the cap of 2", len(l.buckets))
	}
}

func TestLimiterDefaultsForNonPositiveArguments(t *testing.T) {
	l := NewLimiter(0, 0, 0)
	if l.rate != DefaultRatePerSecond || l.burst != DefaultBurst || l.maxKeys != DefaultMaxClients {
		t.Fatalf("defaults not applied: rate=%v burst=%v maxKeys=%d", l.rate, l.burst, l.maxKeys)
	}
}

func TestLimiterNilAllowsEverything(t *testing.T) {
	var l *Limiter
	for i := 0; i < 100; i++ {
		if !l.Allow("any") {
			t.Fatal("a nil limiter must not limit")
		}
	}
}

func TestLimiterConcurrentUse(t *testing.T) {
	l := NewLimiter(1000, 1000, 64)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				l.Allow("nas-a")
			}
		}()
	}
	wg.Wait()
}
