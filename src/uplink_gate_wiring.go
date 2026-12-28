package main

// Sale gating: connecting the uplink measurement to the merchant.
//
// The merchant refuses a sale when a SaleAdmission is installed and denies.
// Nothing installs one by default, so a router that has not opted in keeps
// selling exactly as before — deliberate, and pinned by
// TestSaleRefusedWithoutPolicyKeepsExistingBehaviour in the merchant package.
//
// This file is the only place a policy becomes live. It is opt-in through the
// `uplink_gate` config key:
//
//	off      (default) no gate is installed; behaviour is unchanged
//	observe  the gate exists and logs what it would decide, but never refuses
//	enforce  a denial refuses the sale before any money moves
//
// `observe` exists because turning a fail-closed gate on for the first time on
// a live router should not start refusing sales the operator has never seen
// judged. It uses the same evidence and the same decision, with the refusal
// suppressed — not a second code path to keep in sync.

import (
	"strings"

	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
)

// uplinkGateMode reads the configured mode, defaulting to "off".
//
// An unrecognised value is treated as "off" and reported by the caller:
// refusing to boot over a typo would take a paying router offline, and silently
// treating a typo as "enforce" would refuse sales for a reason nobody asked
// for.
func uplinkGateMode(raw string) (mode string, ok bool) {
	m := strings.ToLower(strings.TrimSpace(raw))
	if m == "" {
		return "off", true
	}
	switch m {
	case "off", "observe", "enforce":
		return m, true
	}
	return "off", false
}

// observedGate wraps a Gate so that "observe" mode never refuses a sale, while
// still recording what the gate decided.
//
// It is a wrapper rather than a flag inside Gate because Gate must stay a pure
// decision: a gate that sometimes lies about its verdict is exactly the kind of
// thing that later gets trusted by mistake. The mode lives here, at the seam
// where the operator opted into it.
type observedGate struct {
	gate  *uplink.Gate
	onSay func(allowed bool, reason string)
}

// AdmitSale always allows, reporting what the gate would have decided.
func (o *observedGate) AdmitSale() (bool, string) {
	allowed, reason := o.gate.MaySell()
	if o.onSay != nil {
		o.onSay(allowed, reason)
	}
	return true, ""
}

// gateFor returns the SaleAdmission to install, or nil for "off".
//
// A nil return is the important case: it means the merchant sees no policy at
// all and keeps its previous behaviour, which is what a router that has not
// configured anything must get.
func gateFor(mode string, gate *uplink.Gate, onSay func(bool, string)) any {
	switch mode {
	case "enforce":
		return gate
	case "observe":
		return &observedGate{gate: gate, onSay: onSay}
	}
	return nil
}
