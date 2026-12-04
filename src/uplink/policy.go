package uplink

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Decision is what policy tells the seller to do. It is a closed set: a seller
// either may take new money or may not, and both outcomes carry a reason a
// human can read.
type Decision struct {
	Sell   bool
	Reason string
	State  DeliveryState
}

// ErrNilSource is returned when policy is asked to decide from no evidence.
var ErrNilSource = errors.New("uplink: no evidence source")

// EvidenceSource yields the newest envelope this seller has. A file-backed
// source and an in-process source are interchangeable; that is the seam that
// lets this be replaced when a spec everyone agrees on lands.
type EvidenceSource interface {
	// Latest returns the current envelope, or an error when none exists. An
	// error is an unknown observation, never an up one.
	Latest(ctx context.Context) (Envelope, error)
}

// Clock is injectable so freshness is testable without sleeping.
type Clock func() time.Time

// Policy decides whether new paid sales may start. It fails closed: every
// condition that is not demonstrably fresh and carried blocks the sale.
//
// The notice a customer receives is emitted by the caller as an output of this
// decision. It is never consulted here, because a notice cannot withhold a sale
// and therefore cannot enforce anything.
type Policy struct {
	Source EvidenceSource
	Now    Clock
	// ExpectedPathID is seller-selected, never inferred from incoming evidence.
	// An empty selection denies sales. Matching labels alone do not prove routing.
	ExpectedPathID string
	// ExpectedBootID and ExpectedConfigGeneration identify the producer the
	// seller trusts. Evidence from any other process lifetime is ignored: a
	// restarted producer inherits nothing.
	ExpectedBootID           string
	ExpectedConfigGeneration int64
	// RequireEntitlement blocks sales when no purchased upstream package is
	// recorded. On by default for a reseller; a zero-float first-token sale
	// sets it false for the bootstrap window only, explicitly.
	RequireEntitlement bool
	// CheckEntitlement is an implementation-local authoritative adapter. It must
	// validate identity, freshness, expiry and remaining allowance, not merely
	// trust the JSON object. Nil or any error denies a sale requiring entitlement.
	CheckEntitlement func(context.Context, Envelope, time.Time) error
}

// NewPolicy validates the seams. A policy without a source cannot decide, and a
// policy without a clock would make freshness untestable.
func NewPolicy(p Policy) (*Policy, error) {
	if p.Source == nil {
		return nil, ErrNilSource
	}
	if p.Now == nil {
		p.Now = time.Now
	}
	return &p, nil
}

// AllowSale returns the decision for a *new* paid sale. It deliberately says
// nothing about existing sessions: cutting off a paying customer mid-session is
// a different decision with a different blast radius, and conflating the two is
// how a router stops serving someone who already paid.
func (p *Policy) AllowSale(ctx context.Context) Decision {
	env, err := p.Source.Latest(ctx)
	if err != nil {
		return Decision{Sell: false, State: StateUnknown, Reason: "no evidence: " + err.Error()}
	}
	if err := env.Validate(); err != nil {
		return Decision{Sell: false, State: StateUnknown, Reason: "unusable evidence: " + err.Error()}
	}
	if p.ExpectedPathID == "" || env.PathID != p.ExpectedPathID {
		return Decision{Sell: false, State: StateUnknown, Reason: "evidence does not match selected customer path"}
	}
	if !env.SameIdentity(p.ExpectedBootID, p.ExpectedConfigGeneration) {
		// A stale boot id or an older config generation means the evidence was
		// produced by a process lifetime that is not the one now serving.
		return Decision{
			Sell:   false,
			State:  StateUnknown,
			Reason: "evidence from another boot or config generation",
		}
	}
	fresh := env.Freshness(p.Now())
	if !fresh.Valid() {
		return Decision{Sell: false, State: StateUnknown, Reason: fresh.Reason}
	}
	// The envelope's own claim must agree with what its customer_path says. An
	// envelope that asserts "up" with no successful payload is rejected rather
	// than trusted: the derivation is the only source of the state.
	derived := DeriveDeliveryState(env.CustomerPath)
	if derived != env.DeliveryState {
		return Decision{
			Sell:   false,
			State:  StateUnknown,
			Reason: fmt.Sprintf("delivery_state %q disagrees with customer_path (%q)", env.DeliveryState, derived),
		}
	}
	if p.RequireEntitlement && env.Entitlement == nil {
		return Decision{Sell: false, State: derived, Reason: "no upstream entitlement recorded"}
	}
	if p.RequireEntitlement {
		if p.CheckEntitlement == nil {
			return Decision{State: StateUnknown, Reason: "no entitlement validator configured"}
		}
		if err := p.CheckEntitlement(ctx, env, p.Now()); err != nil {
			return Decision{State: StateUnknown, Reason: "entitlement validation failed: " + err.Error()}
		}
	}
	switch derived {
	case StateUp:
		return Decision{Sell: true, State: derived, Reason: "customer path fresh and carrying"}
	default:
		return Decision{
			Sell:   false,
			State:  derived,
			Reason: "customer path is " + string(derived),
		}
	}
}
