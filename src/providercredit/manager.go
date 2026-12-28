package providercredit

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ProviderFactory rebuilds the wire client when provider-facing configuration
// changes. It is optional so tests and embedders can supply a stable fake
// Provider while still exercising live price/bounds/timing configuration.
type ProviderFactory func(Config) (Provider, error)

// Manager is the provider-credit state machine. One instance owns one Store;
// the store's file lock plus this mutex are what make invoice creation
// single-flight.
type Manager struct {
	cfg             Config
	p               Provider
	store           *Store
	grant           Granter
	providerFactory ProviderFactory
	now             func() time.Time

	// mu serialises RequestInvoice and Poll. The store is the durable
	// authority, but the whole create->record sequence must be one critical
	// section or two callers can both pass the "is an invoice open?" check.
	mu sync.Mutex
}

// New validates the configuration and wires the state machine. A nil Provider,
// Store or Granter is refused rather than deferred to the first call: a
// half-wired manager would create invoices it can never reconcile.
func New(cfg Config, p Provider, store *Store, grant Granter) (*Manager, error) {
	return newManager(cfg, p, store, grant, nil)
}

// NewWithProviderFactory is New plus a factory used to rebuild the provider
// when its endpoints, credential path or timeout are edited at runtime. The
// Store is deliberately retained: state_file changes are refused instead of
// silently moving payment history to a different journal.
func NewWithProviderFactory(cfg Config, p Provider, store *Store, grant Granter, factory ProviderFactory) (*Manager, error) {
	return newManager(cfg, p, store, grant, factory)
}

func newManager(cfg Config, p Provider, store *Store, grant Granter, factory ProviderFactory) (*Manager, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if p == nil || store == nil || grant == nil {
		return nil, fmt.Errorf("%w: provider, store and granter are all required", ErrInvalidConfig)
	}
	return &Manager{cfg: cfg, p: p, store: store, grant: grant, providerFactory: factory, now: time.Now}, nil
}

// Outcome is the result of one Poll, shaped for the HTTP surface.
type Outcome struct {
	InvoiceID      string      `json:"invoice_id"`
	State          RecordState `json:"state"`
	AccessGranted  bool        `json:"access_granted"`
	AllotmentBytes uint64      `json:"allotment"`
	Metric         string      `json:"metric"`
	Reason         string      `json:"reason,omitempty"`
	// RetryAfterSeconds is the configured poll_interval_seconds hint for a
	// still-open invoice. Zero means terminal or not retryable.
	RetryAfterSeconds int `json:"retry_after,omitempty"`
	// OperatorAction is true when a human must reconcile: the process died
	// inside the grant window, a grant call failed after the point of no
	// return, or settled provider credit did not arrive within the bounded wait.
	OperatorAction bool `json:"operator_action,omitempty"`
}

const abandonedInvoiceGrace = 2 * time.Minute

// RequestInvoice creates one provider invoice for mac using the Manager's
// current configuration. HTTP callers should use RequestInvoiceWithConfig so
// the same live section supplies bounds, price and timing for the whole request.
func (m *Manager) RequestInvoice(ctx context.Context, mac string, amountMicroUSD uint64) (Invoice, error) {
	return m.requestInvoice(ctx, nil, mac, amountMicroUSD)
}

// RequestInvoiceWithConfig is RequestInvoice with an explicitly pinned config
// snapshot. It prevents the cached HTTP manager from combining new bounds with
// the construction-time price after an operator edit.
func (m *Manager) RequestInvoiceWithConfig(ctx context.Context, cfg Config, mac string, amountMicroUSD uint64) (Invoice, error) {
	return m.requestInvoice(ctx, &cfg, mac, amountMicroUSD)
}

// requestInvoice refuses while any record holds the open slot
// (ErrInvoiceOpen) — that is single-flight, not advice. Before refusing it
// reconciles a stale abandoned invoice with the provider; an unpaid expired
// invoice can then release the slot without owner polling.
//
// The pre-payment balance is read before the invoice exists so the delta the
// credit rule measures against is a genuine baseline.
func (m *Manager) requestInvoice(ctx context.Context, cfg *Config, mac string, amountMicroUSD uint64) (Invoice, error) {
	mac = strings.TrimSpace(mac)
	if mac == "" {
		return Invoice{}, ErrMacRequired
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if cfg != nil {
		if err := m.useConfigLocked(*cfg); err != nil {
			return Invoice{}, err
		}
	}
	if !m.cfg.AmountInRange(amountMicroUSD) {
		return Invoice{}, ErrAmountOutOfRange
	}
	allotment, err := AllotmentBytes(amountMicroUSD, m.cfg.PricePerMBMicroUSD)
	if err != nil {
		return Invoice{}, err
	}

	// A grant that was interrupted by a restart is reconciled here rather than
	// left to block sales forever: it becomes grant_failed and surfaces an
	// operator action, exactly as Poll would have decided. It must never be
	// re-granted.
	if _, err := m.reconcileGranting(); err != nil {
		return Invoice{}, err
	}
	if err := m.reclaimAbandonedLocked(ctx); err != nil {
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
		ExpiresAt:             inv.ExpiresAt,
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

// Poll advances one invoice towards a grant using the Manager's current
// configuration.
func (m *Manager) Poll(ctx context.Context, invoiceID string) (Outcome, error) {
	return m.poll(ctx, nil, invoiceID)
}

// PollWithConfig is Poll with the same live configuration snapshot used by the
// request route. Poll interval and the bounded credit wait therefore cannot
// drift from the values the operator just saved.
func (m *Manager) PollWithConfig(ctx context.Context, cfg Config, invoiceID string) (Outcome, error) {
	return m.poll(ctx, &cfg, invoiceID)
}

// poll advances one invoice towards a grant and reports the resulting outcome.
//
// Every branch fails closed. An unreachable provider, an unknown status string
// or a short balance delta never grants. A credit_pending record is never
// expired as unpaid: after the configured bounded wait it becomes
// credit_unresolved for an operator instead.
func (m *Manager) poll(ctx context.Context, cfg *Config, invoiceID string) (Outcome, error) {
	if !validInvoiceID(invoiceID) {
		return Outcome{}, ErrRecordNotFound
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if cfg != nil {
		if err := m.useConfigLocked(*cfg); err != nil {
			return Outcome{}, err
		}
	}

	rec, err := m.store.Get(invoiceID)
	if err != nil {
		return Outcome{}, err
	}

	switch rec.State {
	case RecordGranted, RecordExpired, RecordGrantFailed:
		// Terminal records are no-ops. In particular a granted record never
		// repeats an additive allotment.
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
		// Unknown is never success. A record already known to have been paid
		// still gets its bounded operator-action escape; an unpaid created
		// record remains open because there is no safe basis to expire it.
		if rec.State == RecordCreditPending && m.creditWaitElapsed(rec) {
			return m.unresolvedCreditOutcome(rec)
		}
		out := m.waitingOutcome(rec)
		out.Reason = ReasonProviderStateUnknown
		return out, nil
	}

	if rec.State == RecordCreditPending {
		return m.pollCreditPending(ctx, rec, state)
	}

	// created: a provider-terminal invoice was not paid and can release the
	// slot immediately.
	if state.Terminal() {
		expired, err := m.expireCreated(rec)
		if err != nil {
			return outcomeFor(rec), err
		}
		return outcomeFor(expired), nil
	}
	if !state.Paid() {
		// New or Processing: ordinarily still waiting. If the invoice is past
		// expiry plus grace, reconcile the balance as well before expiring it.
		// A balance rise without settled status is NOT a grant; it moves to
		// credit_pending so a possibly-paid invoice is never discarded.
		if m.invoiceStale(rec) {
			balance, balanceErr := m.p.BalanceMicroUSD(ctx)
			if balanceErr != nil {
				return outcomeFor(rec), fmt.Errorf("%w: could not reconcile an expired invoice balance", ErrProviderUnavailable)
			}
			if creditSufficient(balance, rec.BalanceBeforeMicroUSD, rec.AmountMicroUSD) {
				pending, advanceErr := m.markCreditPending(rec)
				if advanceErr != nil {
					return outcomeFor(rec), advanceErr
				}
				return m.waitingOutcome(pending), nil
			}
			expired, advanceErr := m.expireCreated(rec)
			if advanceErr != nil {
				return outcomeFor(rec), advanceErr
			}
			return outcomeFor(expired), nil
		}
		return m.waitingOutcome(rec), nil
	}

	// The provider says the invoice settled. Settlement is not credit: the
	// only proof that money reached this line is the balance delta.
	balance, err := m.p.BalanceMicroUSD(ctx)
	if err != nil {
		return outcomeFor(rec), fmt.Errorf("%w: could not read the balance after settlement", ErrProviderUnavailable)
	}
	if creditSufficient(balance, rec.BalanceBeforeMicroUSD, rec.AmountMicroUSD) {
		granted, grantErr := m.grantRecord(rec)
		return outcomeFor(granted), grantErr
	}
	pending, err := m.markCreditPending(rec)
	if err != nil {
		return outcomeFor(rec), err
	}
	if m.creditWaitElapsed(pending) {
		return m.unresolvedCreditOutcome(pending)
	}
	return m.waitingOutcome(pending), nil
}

// pollCreditPending handles a record for which settled status was already
// observed. It is never converted to expired: that would erase a possibly-paid
// purchase. Sufficient credit grants exactly once; otherwise the bounded wait
// ends in credit_unresolved with an operator action.
func (m *Manager) pollCreditPending(ctx context.Context, rec Record, state ProviderState) (Outcome, error) {
	if state.Paid() {
		balance, err := m.p.BalanceMicroUSD(ctx)
		if err != nil {
			return outcomeFor(rec), fmt.Errorf("%w: could not read the balance after settlement", ErrProviderUnavailable)
		}
		if creditSufficient(balance, rec.BalanceBeforeMicroUSD, rec.AmountMicroUSD) {
			granted, grantErr := m.grantRecord(rec)
			return outcomeFor(granted), grantErr
		}
	}
	if m.creditWaitElapsed(rec) {
		return m.unresolvedCreditOutcome(rec)
	}
	out := m.waitingOutcome(rec)
	out.Reason = ReasonCreditShort
	return out, nil
}

// reclaimAbandonedLocked reconciles a stale open record before RequestInvoice
// decides whether the single-flight slot is occupied. Provider failure leaves
// the record untouched and refuses the new sale: an unreachable provider is not
// evidence that an old invoice was unpaid.
func (m *Manager) reclaimAbandonedLocked(ctx context.Context) error {
	rec, open, err := m.store.OpenRecord()
	if err != nil || !open {
		return err
	}
	// An unpaid created invoice becomes reclaimable after expiry plus grace.
	// A record already known to be paid instead follows credit_wait_seconds,
	// independently of a potentially much longer provider invoice expiry.
	if !m.invoiceStale(rec) && !(rec.State == RecordCreditPending && m.creditWaitElapsed(rec)) {
		return nil
	}
	st, err := m.p.InvoiceStatus(ctx, rec.ID)
	if err != nil {
		return fmt.Errorf("%w: could not reconcile an abandoned invoice", ErrProviderUnavailable)
	}
	state, known := NormalizeState(st.State)
	if !known {
		if rec.State == RecordCreditPending && m.creditWaitElapsed(rec) {
			_, err := m.unresolvedCredit(rec)
			return err
		}
		return nil
	}
	if rec.State == RecordCreditPending {
		_, err := m.pollCreditPending(ctx, rec, state)
		return err
	}
	if state.Terminal() {
		_, err := m.expireCreated(rec)
		return err
	}
	if state.Paid() {
		balance, balanceErr := m.p.BalanceMicroUSD(ctx)
		if balanceErr != nil {
			return fmt.Errorf("%w: could not reconcile an abandoned invoice balance", ErrProviderUnavailable)
		}
		if creditSufficient(balance, rec.BalanceBeforeMicroUSD, rec.AmountMicroUSD) {
			_, grantErr := m.grantRecord(rec)
			return grantErr
		}
		pending, advanceErr := m.markCreditPending(rec)
		if advanceErr != nil {
			return advanceErr
		}
		if m.creditWaitElapsed(pending) {
			_, err := m.unresolvedCredit(pending)
			return err
		}
		return nil
	}

	// Past expiry plus grace and the provider still says not paid. Read the
	// balance before expiring: a rise is possible payment evidence and must not
	// be thrown away merely because status is lagging.
	balance, err := m.p.BalanceMicroUSD(ctx)
	if err != nil {
		return fmt.Errorf("%w: could not reconcile an abandoned invoice balance", ErrProviderUnavailable)
	}
	if creditSufficient(balance, rec.BalanceBeforeMicroUSD, rec.AmountMicroUSD) {
		_, err := m.markCreditPending(rec)
		return err
	}
	_, err = m.expireCreated(rec)
	return err
}

func (m *Manager) invoiceStale(rec Record) bool {
	if !rec.Open() {
		return false
	}
	expires := rec.ExpiresAt
	if expires.IsZero() {
		expires = rec.CreatedAt.Add(defaultInvoiceTTL)
	}
	return !m.now().Before(expires.Add(abandonedInvoiceGrace))
}

func (m *Manager) creditWaitElapsed(rec Record) bool {
	return rec.State == RecordCreditPending && !m.now().Before(rec.UpdatedAt.Add(m.cfg.CreditWait()))
}

func (m *Manager) waitingOutcome(rec Record) Outcome {
	out := outcomeFor(rec)
	out.RetryAfterSeconds = int(m.cfg.PollInterval() / time.Second)
	return out
}

func (m *Manager) markCreditPending(rec Record) (Record, error) {
	if rec.State == RecordCreditPending {
		return rec, nil
	}
	return m.store.Advance(rec.ID, RecordCreated, RecordCreditPending, func(r *Record) {
		r.Reason = ReasonCreditShort
	})
}

func (m *Manager) expireCreated(rec Record) (Record, error) {
	return m.store.Advance(rec.ID, RecordCreated, RecordExpired, func(r *Record) {
		r.Reason = ReasonInvoiceExpired
	})
}

func (m *Manager) unresolvedCredit(rec Record) (Record, error) {
	return m.store.Advance(rec.ID, RecordCreditPending, RecordGrantFailed, func(r *Record) {
		r.Reason = ReasonCreditUnresolved
	})
}

func (m *Manager) unresolvedCreditOutcome(rec Record) (Outcome, error) {
	failed, err := m.unresolvedCredit(rec)
	if err != nil {
		return outcomeFor(rec), err
	}
	return outcomeFor(failed), nil
}

// grantRecord persists the point of no return before calling the additive
// grant seam. It is shared by ordinary polls and abandoned-invoice
// reconciliation so there is exactly one granting implementation.
func (m *Manager) grantRecord(rec Record) (Record, error) {
	granting, err := m.store.Advance(rec.ID, rec.State, RecordGranting, nil)
	if err != nil {
		return rec, err
	}
	if err := m.grant.GrantAllotment(granting.MacAddress, granting.AllotmentBytes); err != nil {
		failed, advErr := m.store.Advance(granting.ID, RecordGranting, RecordGrantFailed, func(r *Record) {
			r.Reason = ReasonGrantError
		})
		if advErr != nil {
			// The record stays in "granting" durably, which is the safe
			// state: a later poll reports unresolved_grant instead of
			// granting a second time.
			return granting, fmt.Errorf("%w: %w", ErrGrantFailed, err)
		}
		return failed, fmt.Errorf("%w: %w", ErrGrantFailed, err)
	}

	granted, err := m.store.Advance(granting.ID, RecordGranting, RecordGranted, nil)
	if err != nil {
		// The grant landed but the record could not record it. Leave it in
		// "granting" so the next poll reports unresolved_grant for an
		// operator rather than granting again.
		return granting, err
	}
	return granted, nil
}

// useConfigLocked applies one live config snapshot. Price, bounds and timing
// always change together under m.mu. Provider-facing edits rebuild only the
// wire client; the durable Store remains the same single writer. Moving
// state_file at runtime is refused rather than splitting payment history.
func (m *Manager) useConfigLocked(cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.StateFile != m.cfg.StateFile {
		// Moving the journal would split payment history across two stores
		// while the old one still holds open obligations. Refuse the edit's
		// runtime effect; the operator can restart onto the new path.
		return fmt.Errorf("%w: state_file changes require a restart", ErrInvalidConfig)
	}
	if m.providerFactory != nil && providerSettingsChanged(m.cfg, cfg) {
		p, err := m.providerFactory(cfg)
		if err != nil {
			return err
		}
		m.p = p
	}
	m.cfg = cfg
	return nil
}

func providerSettingsChanged(before, after Config) bool {
	return before.Provider != after.Provider ||
		before.BTCPayBaseURL != after.BTCPayBaseURL ||
		before.APIBaseURL != after.APIBaseURL ||
		before.CredentialFile != after.CredentialFile ||
		before.HTTPTimeoutSeconds != after.HTTPTimeoutSeconds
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
