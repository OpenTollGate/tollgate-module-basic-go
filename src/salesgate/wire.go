package salesgate

// Wire the gate into the merchant: one place that turns a merchant's existing
// advertisement and relay list into a Gate that actually closes and opens.
//
// This file is deliberately small. It does not re-implement the offer, does not own
// a relay list of its own, and does not decide anything: it connects a merchant's
// already-signed kind-10021 (and its signing key) to the advertiser, and a
// SwitchPayments to the purchase path, under a policy.
//
// The purchase path currently has no call site, so this file's job is to make the
// gate CONSTRUCTIBLE and to expose the switch a handler must ask. A handler that
// never asks is a handler that is not gated, and no amount of wiring here can fix
// that — so `Unwired` says so at startup instead of being silent.

import (
	"context"
	"fmt"

	"github.com/nbd-wtf/go-nostr"
)

// MerchantWiring is what a caller must supply to gate a merchant's sales.
type MerchantWiring struct {
	// Advertisement returns the merchant's current signed offer JSON, as
	// merchant.GetAdvertisement does.
	Advertisement func() string
	// Relays are the relays the offer is published to and withdrawn from.
	Relays []string
	// SigningKey is the key the advertisement is signed with; a kind-5 deletion
	// signed with any other key will be refused by relays.
	SigningKey string
	// Policy decides whether new sales may start.
	Policy Policy
	// Pool is the relay pool. Injectable so a test does not need the network.
	Pool *nostr.SimplePool
}

// Wired is what a caller gets back: the switch a handler must ask, the gate a loop
// must drive, and an honest statement of what is still unwired.
type Wired struct {
	Gate *Gate
	// Payments is the switch a purchase handler MUST call AcceptToken on before
	// accepting a token.
	Payments *SwitchPayments
	// Advertiser is exported for diagnostics and for a caller that wants to check
	// what is listed.
	Advertiser *RelayAdvertiser
}

// Unwired reports the parts of the enforcement chain that no call site uses yet.
// It exists so a startup log cannot imply a gate is protecting something it is not.
//
// This is not a to-do list for its own sake: each entry names a place where money or
// access is not yet refused by this code.
func Unwired(merchantGated bool) []string {
	var out []string
	if !merchantGated {
		out = append(out, "no purchase handler calls SwitchPayments.AcceptToken: the gate refuses nothing a customer can reach")
	}
	out = append(out,
		"no loop drives Gate.Evaluate: freshness never expires while the process runs, so nothing closes on stale evidence",
		"no customer notice sink is installed: a refused customer is told nothing, which is the intended order but not a working notice",
	)
	return out
}

// Build constructs the enforcement chain for a merchant.
//
// Failure here is fatal for enforcement, so every missing piece is an error rather
// than a default: an advertiser with nowhere to publish, a policy that cannot answer,
// or an advertisement that is not an offer would each produce a gate that looks
// wired and closes nothing.
func Build(ctx context.Context, w MerchantWiring) (Wired, error) {
	if w.Policy == nil {
		return Wired{}, ErrNoPolicy
	}
	if w.Advertisement == nil {
		return Wired{}, fmt.Errorf("salesgate: no advertisement source")
	}
	if len(w.Relays) == 0 {
		return Wired{}, fmt.Errorf("salesgate: no relays to publish to")
	}
	if w.SigningKey == "" {
		return Wired{}, fmt.Errorf("salesgate: no signing key for withdrawal")
	}
	if w.Pool == nil {
		return Wired{}, ErrNoPublisher
	}

	pub := PoolPublisher{Pool: w.Pool, Relays: w.Relays}
	// A fresh advertisement is built per publish, not captured once: the merchant's
	// advertised mint set changes as mints go unhealthy, and republishing a stale
	// capture would advertise a mint that can no longer serve a purchase.
	builder := func() (nostr.Event, error) {
		raw := w.Advertisement()
		if raw == "" {
			return nostr.Event{}, fmt.Errorf("salesgate: the merchant produced no advertisement")
		}
		return ParseAdvertisement(raw)
	}
	adv, err := NewRelayAdvertiser(builder, pub, w.SigningKey)
	if err != nil {
		return Wired{}, err
	}

	pay := &SwitchPayments{}
	gate, err := New(Gate{Policy: w.Policy, Advertiser: adv, Payments: pay})
	if err != nil {
		return Wired{}, err
	}
	_ = ctx
	return Wired{Gate: gate, Payments: pay, Advertiser: adv}, nil
}
