package merchant

// The sale gate's call site.
//
// PurchaseSession decodes the token, pre-checks the mint's fee, then receives the
// money. By the time any of that runs, a customer's e-cash is on the router. So a
// seller that is not selling must refuse BEFORE the first line of that path — not
// after decoding, and certainly not after Receive.
//
// This file is the seam, not the wiring: merchanthook holds an optional gate that
// the app installs at startup. When none is installed, `saleAllowed` returns
// `(false, "…not configured…")` rather than allowing, because a router whose gate
// failed to install must not start selling by default.

import (
	"errors"
	"sync"
)

// SaleGate is what the merchant asks before taking a customer's money.
//
// It is deliberately one method returning a reason. A gate that wanted to explain
// itself in structured form would tempt the call site to interpret the explanation,
// and the only thing this call site may do is proceed or refuse.
type SaleGate interface {
	// RefusalReason returns the reason new paid sales are refused, or "" when they
	// may proceed.
	RefusalReason() string
}

// ErrNotSelling is returned to a customer when the gate is closed. The reason is
// carried in the error so a notice can say why.
var ErrNotSelling = errors.New("merchant: not selling")

var (
	gateMu    sync.RWMutex
	installed SaleGate
	gateSet   bool
)

// InstallSaleGate sets the process-wide sale gate. It is called once, at startup,
// from the wiring code. Installing twice is a programming error and is reported
// rather than silently replacing a gate that may already have closed sales.
func InstallSaleGate(g SaleGate) error {
	gateMu.Lock()
	defer gateMu.Unlock()
	if gateSet {
		return errors.New("merchant: a sale gate is already installed")
	}
	if g == nil {
		return errors.New("merchant: refusing to install a nil sale gate")
	}
	installed = g
	gateSet = true
	return nil
}

// UninstallSaleGate removes the gate. Tests use it; production should never need it,
// because removing the gate makes the merchant refuse every sale.
func UninstallSaleGate() {
	gateMu.Lock()
	defer gateMu.Unlock()
	installed = nil
	gateSet = false
}

// saleAllowed reports whether the merchant may take a customer's money.
//
// The zero case — no gate installed — is a REFUSAL. A router that failed to install
// its gate must not sell: an enforcement bug that only closes the shop is
// recoverable, one that leaves it open takes money for nothing.
func saleAllowed() (bool, string) {
	gateMu.RLock()
	g := installed
	gateMu.RUnlock()
	if g == nil {
		return false, "this router has no sale gate installed: it is not selling"
	}
	if reason := g.RefusalReason(); reason != "" {
		return false, reason
	}
	return true, ""
}
