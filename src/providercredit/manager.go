package providercredit

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// Manager is the provider-credit state machine. One instance owns one Store;
// the store's file lock plus this mutex are what make invoice creation
// single-flight.
type Manager struct {
	cfg   Config
	p     Provider
	store *Store
	grant Granter

	// mu serialises RequestInvoice and Poll. The store is the durable
	// authority, but the whole create->record sequence must be one critical
	// section or two callers can both pass the "is an invoice open?" check.
	mu sync.Mutex
}

// New validates the configuration and wires the state machine. A nil Provider,
// Store or Granter is refused rather than deferred to the first call: a
// half-wired manager would create invoices it can never reconcile.
func New(cfg Config, p Provider, store *Store, grant Granter) (*Manager, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if p == nil || store == nil || grant == nil {
		return nil, fmt.Errorf("%w: provider, store and granter are all required", ErrInvalidConfig)
	}
	return &Manager{cfg: cfg, p: p, store: store, grant: grant}, nil
}

// Outcome is the result of one Poll, shaped for the HTTP surface.
type Outcome struct {
	InvoiceID      string      `json:"invoice_id"`
	State          RecordState `json:"state"`
	AccessGranted  bool        `json:"access_granted"`
	AllotmentBytes uint64      `json:"allotment"`
	Metric         string      `json:"metric"`
	Reason         string      `json:"reason,omitempty"`
	// OperatorAction is true when a human must reconcile: the process died
	// inside the grant window, or a grant call failed after the record had
	// already passed the point of no return.
	OperatorAction bool `json:"operator_action,omitempty"`
}

// RequestInvoice creates one provider invoice for mac. It refuses while any
// record holds the open slot (ErrInvoiceOpen) — that is single-flight, not
// advice: a second invoice would double-charge a customer who only ever sees
// one.
//
// The pre-payment balance is read before the invoice exists so the delta the
// credit rule measures against is a genuine baseline.
func (m *Manager) RequestInvoice(ctx context.Context, mac string, amountMicroUSD uint64) (Invoice, error) {
	mac = strings.TrimSpace(mac)
	if mac == "" {
		return Invoice{}, ErrMacRequired
	}
	if !m.cfg.AmountInRange(amountMicroUSD) {
		return Invoice{}, ErrAmountOutOfRange
	}
	allotment, err := AllotmentBytes(amountMicroUSD, m.cfg.PricePerMBMicroUSD)
	if err != nil {
		return Invoice{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// A grant that was interrupted by a restart is reconciled here rather than
	// left to block sales forever: it becomes grant_failed and surfaces an
	// operator action, exactly as Poll would have decided. It must never be
	// re-granted.
	if _, err := m.reconcileGranting(); err != nil {
		return Invoice{}, err
	}
	if _, open, err := m.store.OpenRecord(); err != nil {
		return Invoice{}, err
	} else if open {
		return Invoice{}, ErrInvoiceOpen
	}

	before, err := m.p.BalanceMicroUSD(ctx)
	if err != nil {
		return Invoice{}, fmt.Errorf("%w: could not read the pre-payment balance", ErrProviderUnavailable)
	}

	inv, err := m.p.CreateInvoice(ctx, amountMicroUSD)
	if err != nil {
		// No record was written, so nothing is left open and no customer
		// can be holding an invoice the router cannot reconcile.
		return Invoice{}, err
	}

	rec := Record{
		ID:                    inv.ID,
		AmountMicroUSD:        amountMicroUSD,
		BalanceBeforeMicroUSD: before,
		MacAddress:            mac,
		AllotmentBytes:        allotment,
		State:                 RecordCreated,
	}
	if _, err := m.store.Create(rec); err != nil {
		// The invoice exists at the provider but was never shown to anyone,
		// so no payment can arrive against it. Refuse rather than hand out a
		// quote this router cannot reconcile.
		return Invoice{}, err
	}
	return inv, nil
}

// Poll advances one invoice towards a grant and reports the resulting outcome.
//
// Every branch fails closed. An unreachable provider, an unknown status string
// or a short balance delta all leave the record exactly where it was and grant
// nothing.
func (m *Manager) Poll(ctx context.Context, invoiceID string) (Outcome, error) {
	if !validInvoiceID(invoiceID) {
		return Outcome{}, ErrRecordNotFound
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	rec, err := m.store.Get(invoiceID)
	if err != nil {
		return Outcome{}, err
	}

	switch rec.State {
	case RecordGranted:
		// Rule 4: re-polling a granted record reports what was granted and
		// touches nothing.
		return outcomeFor(rec), nil
	case RecordExpired:
		return outcomeFor(rec), nil
	case RecordGrantFailed:
		return outcomeFor(rec), nil
	case RecordGranting:
		// Rule 2: this record was found in the grant window, so a previous
		// process wrote the durable intent and then died. Fail closed.
		failed, err := m.reconcileGranting()
		if err != nil {
			return outcomeFor(rec), err
		}
		return outcomeFor(failed), nil
	}

	// The record is created or credit_pending: ask the provider.
	st, err := m.p.InvoiceStatus(ctx, rec.ID)
	if err != nil {
		// Rule: provider unreachable during poll changes nothing.
		return outcomeFor(rec), err
	}
	state, known := NormalizeState(st.State)
	if !known {
		// An unknown state is never success.
		out := outcomeFor(rec)
		out.Reason = ReasonProviderStateUnknown
		return out, nil
	}
	if state.Terminal() {
		expired, err := m.store.Advance(rec.ID, rec.State, RecordExpired, func(r *Record) {
			r.Reason = ReasonInvoiceExpired
		})
		if err != nil {
			return outcomeFor(rec), err
		}
		return outcomeFor(expired), nil
	}
	if !state.Paid() {
		// New or Processing: still waiting, nothing changes.
		return outcomeFor(rec), nil
	}

	// The provider says the invoice settled. Settlement is not credit: the
	// only proof that money reached this line is the balance delta.
	balance, err := m.p.BalanceMicroUSD(ctx)
	if err != nil {
		return outcomeFor(rec), fmt.Errorf("%w: could not read the balance after settlement", ErrProviderUnavailable)
	}
	if !creditSufficient(balance, rec.BalanceBeforeMicroUSD, rec.AmountMicroUSD) {
		if rec.State == RecordCreditPending {
			// Already waiting on credit: a repeat poll is not a transition.
			out := outcomeFor(rec)
			out.Reason = ReasonCreditShort
			return out, nil
		}
		pending, err := m.store.Advance(rec.ID, rec.State, RecordCreditPending, func(r *Record) {
			r.Reason = ReasonCreditShort
		})
		if err != nil {
			return outcomeFor(rec), err
		}
		return outcomeFor(pending), nil
	}

	// Point of no return: the intent is durable before the grant call.
	granting, err := m.store.Advance(rec.ID, rec.State, RecordGranting, nil)
	if err != nil {
		return outcomeFor(rec), err
	}
	if err := m.grant.GrantAllotment(granting.MacAddress, granting.AllotmentBytes); err != nil {
		failed, advErr := m.store.Advance(granting.ID, RecordGranting, RecordGrantFailed, func(r *Record) {
			r.Reason = ReasonGrantError
		})
		if advErr != nil {
			// The record stays in "granting" durably, which is the safe
			// state: a later poll reports unresolved_grant instead of
			// granting a second time.
			return outcomeFor(granting), fmt.Errorf("%w: %w", ErrGrantFailed, err)
		}
		return outcomeFor(failed), fmt.Errorf("%w: %w", ErrGrantFailed, err)
	}

	granted, err := m.store.Advance(granting.ID, RecordGranting, RecordGranted, nil)
	if err != nil {
		// The grant landed but the record could not record it. Leave it in
		// "granting" so the next poll reports unresolved_grant for an
		// operator rather than granting again.
		return outcomeFor(granting), err
	}
	return outcomeFor(granted), nil
}

// reconcileGranting closes out every record left in "granting". A record in
// that state is past the point of no return: a previous process wrote the
// durable intent and an AddAllotment may or may not have run. The allotment
// path is additive, so repeating the grant could hand a customer a second free
// session. The only safe move is grant_failed with unresolved_grant and an
// operator action — the operator can read the customer's watermark and decide.
//
// The caller holds m.mu.
func (m *Manager) reconcileGranting() (Record, error) {
	rec, found, err := m.store.GrantingRecord()
	if err != nil || !found {
		return Record{}, err
	}
	return m.store.Advance(rec.ID, RecordGranting, RecordGrantFailed, func(r *Record) {
		r.Reason = ReasonUnresolvedGrant
	})
}

// creditSufficient implements rule 3: the observed balance rise must cover the
// amount paid. A balance that fell is not credit either.
func creditSufficient(balance, before, amount uint64) bool {
	if balance <= before {
		return false
	}
	return balance-before >= amount
}

func outcomeFor(r Record) Outcome {
	return Outcome{
		InvoiceID:      r.ID,
		State:          r.State,
		AccessGranted:  r.State == RecordGranted,
		AllotmentBytes: r.AllotmentBytes,
		Metric:         "bytes",
		Reason:         r.Reason,
		OperatorAction: r.State == RecordGrantFailed,
	}
}

// Record returns the durable record for an invoice, for the status endpoint.
func (m *Manager) Record(invoiceID string) (Record, error) {
	return m.store.Get(invoiceID)
}

// Open returns the record holding the single-flight slot, if any.
func (m *Manager) Open() (Record, bool) {
	rec, ok, err := m.store.OpenRecord()
	if err != nil {
		return Record{}, false
	}
	return rec, ok
}
