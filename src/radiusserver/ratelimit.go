// Bounded per-client rate limiting for the RADIUS listener.
//
// Original work for tollgate-module-basic-go (plan item B5). The listener is
// reachable by any host on the bound network, so it must not be a CPU or
// wallet amplifier: one source cannot drive unbounded redemptions. The limiter
// is a token bucket per source address, with a hard cap on the number of
// tracked sources so a spoofed-source flood cannot grow the map without bound
// (the oldest-seen source is evicted first — a rate limiter's state is
// disposable, unlike the ledger's).
package radiusserver

import (
	"sync"
	"time"
)

// Defaults chosen for a single router's NAS population: a handful of NASes
// each sending an occasional Access-Request, with headroom for a burst of
// re-authentications when a radio flaps. Deliberately modest, because behind
// each accepted request is a mint call.
const (
	DefaultRatePerSecond = 20
	DefaultBurst         = 40
	DefaultMaxClients    = 4096
)

// Limiter is a bounded per-key token-bucket limiter. It is safe for concurrent
// use. A nil *Limiter allows everything, so a caller can disable limiting by
// passing nil.
type Limiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	maxKeys int
	now     func() time.Time
	buckets map[string]*rateBucket
	seq     uint64
}

type rateBucket struct {
	tokens float64
	last   time.Time
	seen   uint64
}

// NewLimiter builds a limiter. Non-positive arguments fall back to the
// package defaults, so a zero value from config cannot disable limiting by
// accident.
func NewLimiter(ratePerSecond float64, burst, maxKeys int) *Limiter {
	if ratePerSecond <= 0 {
		ratePerSecond = DefaultRatePerSecond
	}
	if burst <= 0 {
		burst = DefaultBurst
	}
	if maxKeys <= 0 {
		maxKeys = DefaultMaxClients
	}
	return &Limiter{
		rate:    ratePerSecond,
		burst:   float64(burst),
		maxKeys: maxKeys,
		now:     time.Now,
		buckets: make(map[string]*rateBucket),
	}
}

// Allow reports whether one request from key may proceed now, consuming one
// token when it may. A nil limiter allows everything.
func (l *Limiter) Allow(key string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxKeys {
			l.evictOldestLocked()
		}
		b = &rateBucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	} else {
		if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
			b.tokens += elapsed * l.rate
			if b.tokens > l.burst {
				b.tokens = l.burst
			}
		}
		b.last = now
	}

	l.seq++
	b.seen = l.seq
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// evictOldestLocked drops the least-recently-seen bucket. Called only when the
// map is at its cap, so it always finds one.
func (l *Limiter) evictOldestLocked() {
	var oldestKey string
	var oldestSeen uint64
	first := true
	for key, b := range l.buckets {
		if first || b.seen < oldestSeen {
			oldestKey, oldestSeen, first = key, b.seen, false
		}
	}
	delete(l.buckets, oldestKey)
}
