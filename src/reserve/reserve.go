// Package reserve implements the optional wallet-side signals around the
// zero-float bootstrap: a low-budget alarm and an optional pre-funded reserve.
//
// The rule this package exists to protect is negative: neither feature may
// become a prerequisite. A router with no funded wallet, no reserve and no
// alarm must still be able to sell its first package by forwarding the
// customer's whole token upstream. Pre-funding is a convenience for an
// operator who wants headroom; it is not the mechanism, and it is not a gate.
package reserve

import (
	"fmt"
	"time"
)

// Policy is the optional reserve configuration. The zero value means "no
// reserve, no alarm", which is the intended default.
type Policy struct {
	// AlarmBelowSat, when positive, raises an alarm when the local balance
	// falls below this many sat. Zero disables the alarm.
	AlarmBelowSat int64
	// TargetSat, when positive, is the balance an operator would like to
	// hold. It is advisory: nothing refuses a sale because of it.
	TargetSat int64
	// PrefundingEnabled reports whether the operator has opted into keeping a
	// funded wallet. False is the default and is not a failure.
	PrefundingEnabled bool
}

// State is one observation of the wallet.
type State struct {
	// BalanceSat is the spendable balance, or -1 when unknown.
	BalanceSat int64
	// ObservedAt is when it was read.
	ObservedAt time.Time
}

// Alarm is a low-budget warning. It is an OUTPUT, like a customer notice: it
// informs an operator and never decides whether a sale may proceed.
type Alarm struct {
	// Level is "warning" or "critical".
	Level string
	// Message is a short sentence for an operator.
	Message string
	// At is when it was raised.
	At time.Time
}

// Evaluate returns an alarm when the balance is low, or false when it is not.
//
// An unknown balance is NOT an alarm and NOT a block: a router that cannot read
// its wallet may still forward a customer's token, and inventing a warning
// from a missing number would train operators to ignore the alarm.
func (p Policy) Evaluate(s State) (Alarm, bool) {
	if p.AlarmBelowSat <= 0 {
		return Alarm{}, false
	}
	if s.BalanceSat < 0 {
		// Unknown: say nothing rather than guess.
		return Alarm{}, false
	}
	at := s.ObservedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if s.BalanceSat == 0 {
		return Alarm{
			Level:   "critical",
			Message: "The local wallet is empty. Sales still work by forwarding the customer's first token upstream; top up only if you want headroom.",
			At:      at.UTC(),
		}, true
	}
	if s.BalanceSat < p.AlarmBelowSat {
		return Alarm{
			Level:   "warning",
			Message: fmt.Sprintf("The local wallet holds %d sat, below the %d sat alarm. Selling is unaffected.", s.BalanceSat, p.AlarmBelowSat),
			At:      at.UTC(),
		}, true
	}
	return Alarm{}, false
}

// Headroom reports how far the balance is from the advisory target.
//
// Negative means the balance is above target. It is advisory only: a router
// below target sells exactly as well as one above it.
func (p Policy) Headroom(s State) (int64, bool) {
	if p.TargetSat <= 0 || s.BalanceSat < 0 {
		return 0, false
	}
	return p.TargetSat - s.BalanceSat, true
}

// BootstrapAllowed reports whether the zero-float first sale may proceed.
//
// It always returns true, and that is the design: the bootstrap path must not
// depend on the wallet. It exists so a caller has one obvious place to ask, and
// so a future change that made funding a prerequisite would have to break a
// named function and its test rather than quietly adding a condition.
func BootstrapAllowed() (bool, string) {
	return true, ""
}

// RequiresFunding reports whether this policy makes a funded wallet a
// prerequisite. It never should, and this exists so a test can assert it.
func (p Policy) RequiresFunding() bool {
	return false
}
