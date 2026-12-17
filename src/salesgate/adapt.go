package salesgate

import (
	"context"
	"errors"
	"sync"

	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
)

// FromUplink adapts an uplink policy to this package's Policy seam.
//
// It exists so the two packages can be replaced independently when a shared spec
// lands: this function is the only place that knows both shapes. An error from the
// uplink policy is passed through as a non-permission, which is what makes the
// adapter safe by construction — there is no path here that turns an error into
// Sell=true.
func FromUplink(p *uplink.Policy) Policy {
	return uplinkPolicy{p: p}
}

type uplinkPolicy struct{ p *uplink.Policy }

// AllowSale implements Policy.
func (u uplinkPolicy) AllowSale(ctx context.Context) (Decision, error) {
	if u.p == nil {
		return Decision{Sell: false, State: "unknown", Reason: "no uplink policy"}, nil
	}
	d := u.p.AllowSale(ctx)
	return Decision{Sell: d.Sell, State: string(d.State), Reason: d.Reason}, nil
}

// SwitchPayments is a real payment gate: a boolean the purchase handler must ask
// before taking money from anyone.
//
// It is closed when constructed. That default is the whole point: a process that
// dies before its first evaluation refuses purchases, rather than serving them
// because nobody said no yet.
//
// The zero value is usable and also closed.
type SwitchPayments struct {
	mu     sync.RWMutex
	open   bool
	reason string
}

// RefuseSale closes the switch. Idempotent.
func (s *SwitchPayments) RefuseSale(_ context.Context, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open = false
	s.reason = reason
	return nil
}

// AcceptSale opens the switch.
func (s *SwitchPayments) AcceptSale(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open = true
	s.reason = ""
	return nil
}

// Allow is what a purchase handler calls before accepting a token. The reason is
// for the customer and is never empty when Allow returns false.
func (s *SwitchPayments) Allow() (reason string, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.open {
		return "", true
	}
	if s.reason == "" {
		return "no uplink evidence has been evaluated yet", false
	}
	return s.reason, false
}

// State reports the switch for diagnostics.
func (s *SwitchPayments) State() (open bool, reason string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.open, s.reason
}

// ErrPurchaseRefused is what a handler should return to a customer when the gate is
// closed. It exists so the refusal is a named condition, not a bare string.
var ErrPurchaseRefused = errors.New("salesgate: this router is not selling")

// AcceptToken is the one call a purchase handler should make before doing anything
// with a customer's token. It returns ErrPurchaseRefused when the gate is closed.
//
// This is deliberately not "check the flag and continue anyway": a handler that
// needs a different refusal message can call Allow and format its own, but it
// cannot accidentally read the switch as open.
func (s *SwitchPayments) AcceptToken() error {
	if _, ok := s.Allow(); !ok {
		return ErrPurchaseRefused
	}
	return nil
}

// StaticAdvertiser is an Advertiser that records the listing state instead of
// publishing it. It exists for wiring tests and for a first integration where the
// publisher is still missing; it does not reach any relay.
type StaticAdvertiser struct {
	mu        sync.Mutex
	listing   bool
	lastError error
}

// Publish implements Advertiser.
func (a *StaticAdvertiser) Publish(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.listing = true
	return nil
}

// Withdraw implements Advertiser.
func (a *StaticAdvertiser) Withdraw(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.listing = false
	return nil
}

// Listed reports whether the static advertiser would be advertising.
func (a *StaticAdvertiser) Listed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.listing
}
