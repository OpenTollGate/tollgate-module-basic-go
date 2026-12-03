package uplink

import (
	"fmt"
	"sync"
	"time"
)

// Notice is what a customer is told. It is an output of a decision, never the
// mechanism that makes the decision: a client can ignore a notice, or never
// receive one, and the router must already have refused the sale.
type Notice struct {
	// Code is a stable token, suitable for a UI string lookup.
	Code string
	// Severity is "info", "warning" or "error".
	Severity string
	// Message is a short sentence for an operator or a customer.
	Message string
	// At is when it was produced.
	At time.Time
}

// Reasons maps a denial reason to a customer-facing code and message.
//
// Every entry here exists because it is a *refusal* the customer will see, not
// because a message was sent and might have been read.
var notices = map[string]Notice{
	"not-carrying":             {Code: "upstream-not-carrying", Severity: "error", Message: "The upstream connection is not delivering traffic, so new purchases are paused."},
	"evidence-stale":           {Code: "upstream-evidence-stale", Severity: "warning", Message: "The last successful connection check is too old to sell on."},
	"evidence-unknown":         {Code: "upstream-unknown", Severity: "error", Message: "Delivery through the upstream could not be measured."},
	"conflicting-evidence":     {Code: "upstream-conflicting", Severity: "error", Message: "Conflicting connection measurements; refusing new purchases."},
	"no-required-probes":       {Code: "upstream-unconfigured", Severity: "error", Message: "No connection checks are configured, so nothing may be sold."},
	"purchase-outcome-unknown": {Code: "purchase-unknown", Severity: "warning", Message: "A previous purchase has an unknown outcome; new purchases are paused until it is reconciled."},
}

// NoticeFor returns the customer-facing notice for a verdict, or false when
// the verdict allows a sale and there is nothing to say.
func NoticeFor(v Verdict, at time.Time) (Notice, bool) {
	if v.Allowed {
		return Notice{}, false
	}
	n, ok := notices[v.Reason]
	if !ok {
		n = Notice{Code: "upstream-refused", Severity: "error", Message: "New purchases are refused."}
	}
	n.At = at.UTC()
	return n, true
}

// Gate holds the sale decision and the last notice.
//
// Allowing is never the zero value: a Gate that was never updated denies.
type Gate struct {
	mu       sync.RWMutex
	verdict  Verdict
	notice   Notice
	hasNote  bool
	now      func() time.Time
	snapshot Snapshot
	required Required
}

// NewGate returns a gate that refuses until it is given evidence.
func NewGate(now func() time.Time) *Gate {
	if now == nil {
		now = time.Now
	}
	return &Gate{now: now, verdict: Verdict{Reason: "evidence-unknown", Explanation: "not yet evaluated"}}
}

// Evaluate updates the gate from a snapshot and returns the verdict.
//
// It always stores the verdict before returning, so a concurrent reader sees a
// decision that is consistent with the notice produced for it.
func (g *Gate) Evaluate(snap Snapshot, required Required) Verdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	snap.Evidence = append([]Evidence(nil), snap.Evidence...)
	snap.Reported = append([]ReportedEntitlement(nil), snap.Reported...)
	g.snapshot = snap
	g.required = append(Required(nil), required...)
	g.refreshLocked()
	return g.verdict
}

// MaySell reports whether a new ordinary sale may start, and why not.
func (g *Gate) MaySell() (bool, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refreshLocked()
	return g.verdict.Allowed, g.verdict.Reason
}

// AdmitSale makes Gate satisfy merchant.SaleAdmission, so the merchant can be
// given a Gate directly with no adapter type in between.
//
// It is the same question as MaySell and delegates to it: two spellings of one
// decision would be a way for the two to drift. Kept as a named method rather
// than changing MaySell, because MaySell reads naturally at the call sites
// that already use it and this name is fixed by the merchant's contract.
func (g *Gate) AdmitSale() (bool, string) { return g.MaySell() }

// refreshLocked checks age at admission time even when the producer stopped.
func (g *Gate) refreshLocked() {
	if g.required == nil && g.snapshot.SchemaVersion == 0 {
		g.verdict = Verdict{Reason: "evidence-unknown", Explanation: "not yet evaluated"}
		return
	}
	now := time.Now
	if g.now != nil {
		now = g.now
	}
	at := now()
	g.verdict = Decide(g.snapshot, g.required, at)
	g.notice, g.hasNote = NoticeFor(g.verdict, at)
}

// LastNotice returns the most recent customer notice, if any.
func (g *Gate) LastNotice() (Notice, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.notice, g.hasNote
}

// Explain renders a verdict for a log line. It never claims a notice was
// delivered, because delivery is the transport's business and cannot be
// assumed at the point of refusal.
func (g *Gate) Explain() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.verdict.Allowed {
		return "allowed: " + g.verdict.Explanation
	}
	return fmt.Sprintf("denied (%s): %s", g.verdict.Reason, g.verdict.Explanation)
}
