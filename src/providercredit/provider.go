// Package providercredit turns a payment made against a third-party provider's
// own BOLT11 invoice into locally granted access credit.
//
// The router never mints ecash here: it observes that the provider's balance
// rose by at least the amount the customer paid, and only then opens the gate.
// The provider's balance is the single authority on whether money arrived, and
// settlement alone is never sufficient — a settled invoice with no matching
// balance delta means the credit has not landed yet.
//
// Every amount is integer micro-USD (1 USD = 1_000_000). No float64 is used
// for money anywhere in this package; wire values that arrive as JSON numbers
// are parsed as decimal strings.
//
// Crash discipline: the durable record for an invoice is written with
// atomic-rename before any state that a restart could act on, and the
// "granting" state is persisted before the grant call. A restart that finds
// "granting" fails closed instead of granting again, because the router's
// allotment path is additive and a repeated grant is a free session.
package providercredit

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Invoice is a provider invoice as handed to the customer.
type Invoice struct {
	ID        string    `json:"id"`
	Bolt11    string    `json:"bolt11,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

// Status is the provider's own view of one invoice.
type Status struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	PaidMicroUSD uint64 `json:"paid_micro_usd"`
	DueMicroUSD  uint64 `json:"due_micro_usd"`
}

// Provider is the third-party cashier. Implementations must be safe for
// concurrent use; the Manager serialises its own calls, but a Provider may be
// shared with health checks.
type Provider interface {
	CreateInvoice(ctx context.Context, amountMicroUSD uint64) (Invoice, error)
	InvoiceStatus(ctx context.Context, invoiceID string) (Status, error)
	BalanceMicroUSD(ctx context.Context) (uint64, error)
}

// Granter is the router's own access-granting seam. It is the same additive
// path a Cashu or Lightning purchase takes after its own confirmation step:
// add to the customer's watermark, then open the gate.
type Granter interface {
	GrantAllotment(macAddress string, allotment uint64) error
}

// ProviderState is the normalised provider lifecycle value.
type ProviderState string

const (
	StateNew        ProviderState = "New"
	StateProcessing ProviderState = "Processing"
	StateSettled    ProviderState = "Settled"
	StateConfirmed  ProviderState = "Confirmed"
	StateExpired    ProviderState = "Expired"
	StateInvalid    ProviderState = "Invalid"
)

// stateTable is the single normalisation table. Anything absent from it is
// unknown, and unknown is never success: callers must block on it.
var stateTable = map[string]ProviderState{
	"new":        StateNew,
	"processing": StateProcessing,
	"settled":    StateSettled,
	"confirmed":  StateConfirmed,
	"expired":    StateExpired,
	"invalid":    StateInvalid,
}

// NormalizeState maps one wire state string onto the table above. ok is false
// for any value the table does not name; that must be treated as "not paid".
func NormalizeState(s string) (ProviderState, bool) {
	v, ok := stateTable[strings.ToLower(strings.TrimSpace(s))]
	return v, ok
}

// Paid reports whether the state means the provider took the money.
func (s ProviderState) Paid() bool {
	return s == StateSettled || s == StateConfirmed
}

// Terminal reports whether the invoice can no longer be paid.
func (s ProviderState) Terminal() bool {
	return s == StateExpired || s == StateInvalid
}

// Errors returned by this package. Callers branch with errors.Is; the wrapped
// text never contains provider credentials.
var (
	// ErrCreditBelowOneMB refuses a credit too small to buy one megabyte.
	ErrCreditBelowOneMB = errors.New("providercredit: credit rounds below one megabyte")
	// ErrAmountOverflow refuses a conversion that would wrap uint64 bytes.
	ErrAmountOverflow = errors.New("providercredit: allotment would overflow uint64 bytes")
	// ErrPriceZero refuses a non-positive price per megabyte.
	ErrPriceZero = errors.New("providercredit: price per megabyte must be greater than zero")
	// ErrAmountFormat refuses an unparseable decimal amount.
	ErrAmountFormat = errors.New("providercredit: malformed decimal amount")
	// ErrInvalidConfig refuses an unusable configuration.
	ErrInvalidConfig = errors.New("providercredit: invalid configuration")
	// ErrInvoiceOpen refuses a second invoice while one is still open.
	ErrInvoiceOpen = errors.New("providercredit: a provider invoice is already open")
	// ErrAmountOutOfRange refuses an amount outside the configured bounds.
	ErrAmountOutOfRange = errors.New("providercredit: amount outside configured range")
	// ErrMacRequired refuses a request with no customer identity.
	ErrMacRequired = errors.New("providercredit: mac address is required")
	// ErrProviderUnavailable reports a provider call that did not answer. The
	// caller keeps the record as it was and tries again later.
	ErrProviderUnavailable = errors.New("providercredit: provider unavailable")
	// ErrGrantFailed reports a grant attempt that did not succeed.
	ErrGrantFailed = errors.New("providercredit: access grant failed")
	// ErrStoreRefused reports a durable-store operation that was refused.
	ErrStoreRefused = errors.New("providercredit: purchase store refused the operation")
	// ErrRecordNotFound reports an unknown invoice id.
	ErrRecordNotFound = errors.New("providercredit: purchase record not found")
)

// Operator-facing reasons recorded on a failed or waiting record.
const (
	// ReasonUnresolvedGrant marks a record recovered in "granting": the
	// process died between the durable intent and the outcome. An operator
	// must check the customer's watermark before anything else.
	ReasonUnresolvedGrant = "unresolved_grant"
	// ReasonCreditShort marks a settled invoice whose balance delta has not
	// landed yet.
	ReasonCreditShort = "credit_short"
	// ReasonCreditUnresolved marks a paid invoice whose balance delta stayed
	// short past credit_wait_seconds. It is terminal and requires operator
	// reconciliation; the router neither grants nor pretends the invoice was
	// unpaid, and never retries an additive allotment automatically.
	ReasonCreditUnresolved = "credit_unresolved"
	// ReasonGrantError marks a grant call that returned an error.
	ReasonGrantError = "grant_error"
	// ReasonAllotmentRefused marks an amount that no longer converts to a
	// positive allotment under the current price.
	ReasonAllotmentRefused = "allotment_refused"
	// ReasonProviderStateUnknown marks a status value outside the table.
	ReasonProviderStateUnknown = "provider_state_unknown"
	// ReasonInvoiceExpired marks a provider-expired or invalid invoice.
	ReasonInvoiceExpired = "provider_invoice_expired"
)
