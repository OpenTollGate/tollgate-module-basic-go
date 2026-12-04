// Package reserve tracks what the router holds at each mint, and raises alarms when a
// balance runs low.
//
// The rule this package exists to keep: AN ALARM IS AN OUTPUT, NEVER A GATE. A funded
// wallet is a convenience for repeat purchases, not a prerequisite for selling. Turning
// a low-budget warning into a refusal would convert a monitoring signal into an outage,
// and would quietly destroy the zero-float bootstrap — the case where the customer's
// first token is the only value in the system.
//
// So nothing here returns a sale decision. `Alarm` describes a condition; callers report
// it. `Funded` answers a question nobody is required to ask.
package reserve

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// Level is how urgent a balance condition is.
type Level string

const (
	// LevelWarn means the balance is below the mint's comfortable floor but the router
	// can still buy.
	LevelWarn Level = "warn"
	// LevelEmpty means nothing is left at that mint. Purchases there will fail at the
	// mint, which is a fact worth reporting and not a reason to close the shop: another
	// mint may be healthy, and a customer's own token may need no float at all.
	LevelEmpty Level = "empty"
)

// Alarm is one statement about one mint.
type Alarm struct {
	Mint    string
	Level   Level
	Balance uint64
	Floor   uint64
	At      time.Time
}

// String renders an alarm for a log line, without interpretation.
func (a Alarm) String() string {
	return fmt.Sprintf("%s at %s: %d left, floor %d", a.Level, a.Mint, a.Balance, a.Floor)
}

// Policy is the operator's per-mint floor. It belongs to configuration, not to this
// package: what counts as "low" is a deployment decision.
type Policy struct {
	// Floors maps a mint URL to the balance below which a warning is raised. A mint with
	// no floor never warns.
	Floors map[string]uint64
	// Now is injectable so alarms are testable without sleeping.
	Now func() time.Time
}

// Reserve holds the last known balance at each mint.
//
// Balances are what the router BELIEVES it holds. This package does not ask a mint; a
// caller that has a wallet feeds it. A stale belief produces a stale alarm, which is a
// diagnostic problem rather than a money problem, because nothing here gates a sale.
type Reserve struct {
	mu       sync.RWMutex
	balances map[string]uint64
	seen     map[string]time.Time
	policy   Policy
}

// New returns an empty reserve.
func New(p Policy) *Reserve {
	if p.Now == nil {
		p.Now = time.Now
	}
	return &Reserve{
		balances: map[string]uint64{},
		seen:     map[string]time.Time{},
		policy:   p,
	}
}

// Observe records a balance for a mint, as reported by whatever asked.
func (r *Reserve) Observe(mintURL string, balance uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.balances[mintURL] = balance
	r.seen[mintURL] = r.policy.Now()
}

// Balance reports the last observed balance and whether one was ever observed.
//
// An unobserved mint is not zero. Reporting zero would raise an "empty" alarm about a
// mint nobody asked, and an operator chasing that alarm learns to ignore alarms.
func (r *Reserve) Balance(mintURL string) (uint64, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.balances[mintURL]
	return b, ok
}

// Alarms returns every condition worth telling the operator about, sorted by mint so a
// log diff between two runs is readable.
//
// Only observed balances can alarm. This is the one place an absence is deliberately not
// treated as a failure: an unmeasured mint is unknown, and an alarm about the unknown
// would fire forever.
func (r *Reserve) Alarms() []Alarm {
	r.mu.RLock()
	defer r.mu.RUnlock()
	now := r.policy.Now()
	var out []Alarm
	for mint, floor := range r.policy.Floors {
		balance, observed := r.balances[mint]
		if !observed {
			continue
		}
		switch {
		case balance == 0:
			out = append(out, Alarm{Mint: mint, Level: LevelEmpty, Balance: balance, Floor: floor, At: now})
		case balance < floor:
			out = append(out, Alarm{Mint: mint, Level: LevelWarn, Balance: balance, Floor: floor, At: now})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mint < out[j].Mint })
	return out
}

// Funded reports whether any observed mint holds anything. It is a question, not a
// permission: no code is required to ask it, and the zero-float bootstrap is exactly the
// case where the answer is false and sales still work.
func (r *Reserve) Funded() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, b := range r.balances {
		if b > 0 {
			return true
		}
	}
	return false
}

// FundedWith reports whether the total observed balance is at least want. It exists for
// an operator dashboard and for a pre-funding hint; nothing in the money path calls it.
func (r *Reserve) FundedWith(want uint64) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var total uint64
	for _, b := range r.balances {
		total += b
	}
	return total >= want
}

// Age reports how long ago a mint's balance was observed, and whether it ever was. A
// stale balance is a stale alarm, never a wrong sale.
func (r *Reserve) Age(mintURL string) (time.Duration, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	at, ok := r.seen[mintURL]
	if !ok {
		return 0, false
	}
	return r.policy.Now().Sub(at), true
}
