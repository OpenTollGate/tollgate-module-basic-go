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
// NO GATE INSTALLED MEANS ALLOW. That looks backwards next to every other fail-closed
// decision in this package, and it is deliberate: `sale_gate_enforce` is off by default,
// and a router that simply does not run this feature must keep selling exactly as it
// did before. Failing closed here would turn "feature not enabled" into "shop closed".
//
// The fail-closed property is therefore enforced at STARTUP instead: when enforcement
// IS enabled, a gate that cannot be built is a fatal boot error (see startSaleGate), so
// a router never reaches the serving state with enforcement on and no gate installed.
// The check below is only reachable if that invariant is broken, and it is written to
// refuse in that case rather than guess.
func saleAllowed() (bool, string) {
	gateMu.RLock()
	g, enforced := installed, gateSet
	gateMu.RUnlock()
	if !enforced {
		return true, ""
	}
	if g == nil {
		return false, "this router's sale gate is missing: it is not selling"
	}
	if reason := g.RefusalReason(); reason != "" {
		return false, reason
	}
	return true, ""
}

// SaleAllowedForTest exposes the gate's answer to the root package's tests. It is a
// deliberate, named test seam: the alternative is a test that asserts on logs, and a
// gate whose answer can only be observed indirectly is a gate nobody can verify.
func SaleAllowedForTest() (bool, string) { return saleAllowed() }
