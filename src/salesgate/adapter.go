package salesgate

// MerchantGateAdaptor is the merchant's view of this package: one method, a reason
// string, and nothing to interpret.
//
// It exists so the merchant module does not import uplink or salesgate. The merchant
// asks a one-method interface; this adaptor answers it from a Gate. That keeps the
// direction of dependency pointing outward from the merchant, so a spec change lands
// here and nowhere near the money path.

import (
	"context"
	"sync"
	"time"
)

// MerchantGateAdapter answers "may this merchant take money?" from a Gate.
type MerchantGateAdapter struct {
	Gate *Gate
	// Every forces a fresh evaluation when the cached answer is older than this. It
	// exists because the merchant asks on every purchase, and evaluating an uplink
	// policy per purchase would re-read a file for every token.
	Every time.Duration
	Now   func() time.Time

	mu        sync.Mutex
	lastAt    time.Time
	lastWhy   string
	evaluated bool
}

// RefusalReason implements the merchant's SaleGate: "" means sell, anything else is
// the reason shown to the customer.
//
// A gate that cannot evaluate refuses. An adapter with no Gate refuses. There is no
// input to this method that produces permission by accident.
func (a *MerchantGateAdapter) RefusalReason() string {
	if a == nil || a.Gate == nil {
		return "this router has no sale gate: it is not selling"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	at := now()
	if a.evaluated && a.Every > 0 && at.Sub(a.lastAt) < a.Every {
		return a.lastWhy
	}
	out := a.Gate.Evaluate(context.Background())
	a.evaluated = true
	a.lastAt = at
	if out.Sell {
		a.lastWhy = ""
		return ""
	}
	if out.Reason == "" {
		// A refusal with no reason is still a refusal; the customer gets a usable
		// sentence rather than a silent "no".
		a.lastWhy = "this router is not selling right now"
		return a.lastWhy
	}
	a.lastWhy = out.Reason
	return a.lastWhy
}
