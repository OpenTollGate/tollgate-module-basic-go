package merchant

import "fmt"

// SaleAdmission decides whether a new ordinary sale may start on the path the
// router is currently selling.
//
// It is an interface rather than a direct dependency on any particular policy
// package. That is deliberate: merchant is its own Go module and the root
// module imports it, so importing a policy package from here would be a cycle.
// The contract is narrow — one question, one stable refusal reason — so an
// implementation can live in the root module, in a test, or in a future
// shared-spec adapter without this package changing.
type SaleAdmission interface {
	// AdmitSale reports whether a new sale may start, and a stable reason
	// token when it may not.
	AdmitSale() (bool, string)
}

// SetSaleAdmission installs the admission policy. A nil policy is not an
// error: it means the router has not been given a way to measure its path, and
// sales that need a measured path are then refused rather than assumed healthy.
func (m *Merchant) SetSaleAdmission(a SaleAdmission) {
	m.saleAdmissionMu.Lock()
	m.saleAdmission = a
	m.saleAdmissionMu.Unlock()
}

// saleAdmissionConfigured reports whether a policy is installed. When it is
// not, the router has not opted into measuring its uplink and purchasing keeps
// its previous behaviour; once a policy is installed, it is mandatory and a
// denial refuses the sale.
func (m *Merchant) saleAdmissionConfigured() bool {
	m.saleAdmissionMu.RLock()
	defer m.saleAdmissionMu.RUnlock()
	return m.saleAdmission != nil
}

// SaleRefused reports whether a new sale would be refused right now, and why.
//
// It is the same decision PurchaseSession makes, exposed so an operator (or a
// status page) can see why the router is not selling without reading logs and
// without attempting a purchase. It has no side effects: nothing is charged,
// no notice is created.
func (m *Merchant) SaleRefused() (bool, string) { return m.saleRefused() }

// saleRefused reports whether a new sale must be refused before any money
// moves, and the refusal reason.
//
// The rule this enforces: once a router has been given a way to measure the
// path it sells, a sale is refused unless that measurement says it is
// carrying. Absent measurement, an explicit denial and a reason-less denial
// all arrive here as "refuse".
func (m *Merchant) saleRefused() (bool, string) {
	m.saleAdmissionMu.RLock()
	a := m.saleAdmission
	m.saleAdmissionMu.RUnlock()
	if a == nil {
		// No policy installed: this router has not opted into measuring its
		// uplink, so purchasing behaves as before. Once a policy IS
		// installed, an absent measurement is a denial (see below).
		return false, ""
	}
	ok, reason := a.AdmitSale()
	if ok {
		return false, ""
	}
	if reason == "" {
		// An admission policy that denies without saying why is still a
		// denial; do not let an empty reason read as permission downstream.
		reason = "refused"
	}
	return true, reason
}

// Refusal reason tokens. This vocabulary is shared with the uplink package and
// with the portal, kept as constants here so a typo cannot silently become a
// different reason.
const (
	// ReasonNotCarrying means a probe positively failed: the path exists but
	// is not delivering.
	ReasonNotCarrying = "not-carrying"
	// ReasonStale means a required measurement is too old to act on.
	ReasonStale = "evidence-stale"
	// ReasonUnknown means a required measurement was never made.
	ReasonUnknown = "evidence-unknown"
	// ReasonConflicting means two measurements of one thing disagree.
	ReasonConflicting = "conflicting-evidence"
	// ReasonUnconfigured means no probes are configured.
	ReasonUnconfigured = "no-required-probes"
	// ReasonPurchaseUnknown means a previous purchase outcome is unresolved.
	ReasonPurchaseUnknown = "purchase-outcome-unknown"
)

// refusalNotice maps a refusal reason to the code and sentence a customer sees.
//
// This is an OUTPUT of the refusal. It is not what makes the refusal happen: a
// client that never receives this notice has still had its purchase refused,
// because saleRefused was consulted before any money moved.
func refusalNotice(reason string) (code, message string) {
	switch reason {
	case ReasonNotCarrying:
		return "upstream-not-carrying", "The upstream connection is not delivering traffic, so new purchases are paused."
	case ReasonStale:
		return "upstream-evidence-stale", "The last successful connection check is too old to sell on, so new purchases are paused."
	case ReasonUnknown, ReasonUnconfigured, ReasonConflicting:
		return "upstream-unknown", "Delivery through the upstream could not be measured, so new purchases are paused."
	case ReasonPurchaseUnknown:
		return "purchase-unknown", "A previous purchase has an unknown outcome; new purchases are paused until it is reconciled."
	}
	return "upstream-refused", "New purchases are paused."
}

// describeRefusal is the log-facing summary. It never claims a notice was
// delivered, because delivery is the transport's business and cannot be
// assumed at the point of refusal.
func describeRefusal(reason string) string {
	code, _ := refusalNotice(reason)
	return fmt.Sprintf("sale refused before payment: %s", code)
}
