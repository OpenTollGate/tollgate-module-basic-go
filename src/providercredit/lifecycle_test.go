package providercredit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// An abandoned, provider-unpaid invoice must not hold the single-flight slot
// forever. Expiry alone is not enough: the sweep reads status AND balance before
// changing the durable record.
func TestAbandonedUnpaidInvoiceIsReconciledAndFreesSlot(t *testing.T) {
	m, p, g, store := newTestManager(t)
	now := time.Now()
	m.now = func() time.Time { return now }
	p.setBalance(0)
	p.setStatus("New")
	p.invoice = Invoice{ID: "inv-abandoned", ExpiresAt: now.Add(-time.Hour)}

	first, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:40", 3*testPrice)
	if err != nil {
		t.Fatalf("first RequestInvoice: %v", err)
	}
	created, err := store.Get(first.ID)
	if err != nil {
		t.Fatalf("Get created record: %v", err)
	}
	if !created.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("persisted expiry = %v, want %v", created.ExpiresAt, first.ExpiresAt)
	}

	// The owner never polls. A later request reconciles the stale record with
	// New + no balance rise, expires it, and only then creates the next invoice.
	p.invoice = Invoice{ID: "inv-after-abandonment", ExpiresAt: now.Add(time.Hour)}
	second, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:41", 3*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice after abandonment: %v", err)
	}
	if second.ID != "inv-after-abandonment" {
		t.Fatalf("second invoice id = %q", second.ID)
	}
	old, err := store.Get(first.ID)
	if err != nil {
		t.Fatalf("expired record was not retained: %v", err)
	}
	if old.State != RecordExpired || old.Reason != ReasonInvoiceExpired {
		t.Fatalf("old record = %+v, want expired/provider_invoice_expired", old)
	}
	expectGrants(t, g, 0)
	if creates, statuses, _ := p.counts(); creates != 2 || statuses == 0 {
		t.Fatalf("provider calls creates=%d statuses=%d, want 2 and at least 1", creates, statuses)
	}
}

// Provider failure is not proof of non-payment. The abandoned record remains
// untouched and no replacement invoice is created.
func TestAbandonedInvoiceProviderFailureFailsClosed(t *testing.T) {
	m, p, g, store := newTestManager(t)
	now := time.Now()
	m.now = func() time.Time { return now }
	p.setBalance(0)
	p.invoice = Invoice{ID: "inv-unreachable", ExpiresAt: now.Add(-time.Hour)}
	first, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:42", 3*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	p.setStatusErr(ErrProviderUnavailable)
	p.invoice = Invoice{ID: "inv-must-not-be-created", ExpiresAt: now.Add(time.Hour)}

	if _, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:43", 3*testPrice); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("second RequestInvoice error = %v, want ErrProviderUnavailable", err)
	}
	rec, err := store.Get(first.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.State != RecordCreated {
		t.Fatalf("provider failure changed abandoned record to %q", rec.State)
	}
	if creates, _, _ := p.counts(); creates != 1 {
		t.Fatalf("CreateInvoice calls = %d, want 1 (no replacement during ambiguous reconciliation)", creates)
	}
	expectGrants(t, g, 0)
}

// A stale status that says not paid but a balance that rose is possible payment
// evidence. It moves to credit_pending, never to expired and never to granted.
func TestAbandonedInvoiceWithBalanceRiseIsNotExpired(t *testing.T) {
	m, p, g, store := newTestManager(t)
	now := time.Now()
	m.now = func() time.Time { return now }
	const amount = 3 * testPrice
	p.setBalance(0)
	p.invoice = Invoice{ID: "inv-lagging-status", ExpiresAt: now.Add(-time.Hour)}
	first, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:44", amount)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	p.setStatus("New")
	p.setBalance(amount)

	if _, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:45", amount); !errors.Is(err, ErrInvoiceOpen) {
		t.Fatalf("second RequestInvoice error = %v, want ErrInvoiceOpen", err)
	}
	rec, err := store.Get(first.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.State != RecordCreditPending || rec.Reason != ReasonCreditShort {
		t.Fatalf("record = %+v, want credit_pending/credit_short", rec)
	}
	expectGrants(t, g, 0)
}

// Settled-but-uncredited is a paid record, not an expired unpaid one. The
// configured bounded wait ends in credit_unresolved/operator action and frees
// the slot without granting or deleting the payment history.
func TestCreditPendingBoundedWaitSurfacesOperatorActionAndFreesSlot(t *testing.T) {
	m, p, g, store := newTestManager(t)
	now := time.Now()
	m.now = func() time.Time { return now }
	const amount = 4 * testPrice
	p.setBalance(0)
	p.setStatus("Settled")
	// Keep the provider expiry in the future: credit_wait_seconds, not invoice
	// TTL, is what bounds an abandoned credit_pending record.
	p.invoice = Invoice{ID: "inv-credit-wait", ExpiresAt: now.Add(time.Hour)}
	first, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:46", amount)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	if out := mustOutcome(t, m, first.ID); out.State != RecordCreditPending {
		t.Fatalf("first poll = %+v, want credit_pending", out)
	}

	if _, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:47", amount); !errors.Is(err, ErrInvoiceOpen) {
		t.Fatalf("second RequestInvoice error = %v, want ErrInvoiceOpen while credit wait is running", err)
	}
	pending, err := store.Get(first.ID)
	if err != nil {
		t.Fatalf("Get pending: %v", err)
	}
	if pending.State != RecordCreditPending {
		t.Fatalf("state = %q, want credit_pending", pending.State)
	}

	now = now.Add(m.cfg.CreditWait() + time.Minute)
	p.invoice = Invoice{ID: "inv-after-credit-wait", ExpiresAt: now.Add(time.Hour)}
	second, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:47", amount)
	if err != nil {
		t.Fatalf("RequestInvoice after bounded wait: %v", err)
	}
	if second.ID != "inv-after-credit-wait" {
		t.Fatalf("second id = %q", second.ID)
	}
	unresolved, err := store.Get(first.ID)
	if err != nil {
		t.Fatalf("Get unresolved: %v", err)
	}
	if unresolved.State != RecordGrantFailed || unresolved.Reason != ReasonCreditUnresolved {
		t.Fatalf("record = %+v, want grant_failed/credit_unresolved", unresolved)
	}
	out := mustOutcome(t, m, first.ID)
	if !out.OperatorAction || out.AccessGranted || out.Reason != ReasonCreditUnresolved {
		t.Fatalf("outcome = %+v, want non-granted credit_unresolved operator action", out)
	}
	expectGrants(t, g, 0)
}

// Both timing knobs have direct runtime effects: poll_interval_seconds is the
// waiting Retry-After hint, and credit_wait_seconds bounds credit_pending.
func TestTimingControlsDriveRetryHintAndBoundedWait(t *testing.T) {
	m, p, g, store := newTestManager(t)
	now := time.Now()
	m.now = func() time.Time { return now }
	m.cfg.PollIntervalSeconds = 17
	m.cfg.CreditWaitSeconds = 10
	p.setBalance(0)
	p.invoice = Invoice{ID: "inv-timing", ExpiresAt: now.Add(time.Hour)}
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:48", 2*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}

	p.setStatus("New")
	waiting := mustOutcome(t, m, inv.ID)
	if waiting.State != RecordCreated || waiting.RetryAfterSeconds != 17 {
		t.Fatalf("waiting outcome = %+v, want created with retry_after=17", waiting)
	}

	p.setStatus("Settled")
	pending := mustOutcome(t, m, inv.ID)
	if pending.State != RecordCreditPending || pending.RetryAfterSeconds != 17 {
		t.Fatalf("pending outcome = %+v, want credit_pending with retry_after=17", pending)
	}
	now = now.Add(11 * time.Second)
	unresolved := mustOutcome(t, m, inv.ID)
	if unresolved.State != RecordGrantFailed || unresolved.Reason != ReasonCreditUnresolved || !unresolved.OperatorAction {
		t.Fatalf("outcome after credit wait = %+v, want credit_unresolved operator action", unresolved)
	}
	if unresolved.RetryAfterSeconds != 0 {
		t.Fatalf("terminal unresolved outcome has retry_after=%d", unresolved.RetryAfterSeconds)
	}
	rec, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.State != RecordGrantFailed || rec.Reason != ReasonCreditUnresolved {
		t.Fatalf("durable record = %+v", rec)
	}
	expectGrants(t, g, 0)
}

// Provider-facing edits rebuild only the wire client. The same live snapshot
// also supplies price and bounds, while the original durable store remains the
// single writer for payment history.
func TestLiveConfigRebuildsProviderWithoutReplacingStore(t *testing.T) {
	cfg := testConfig(t)
	store := mustStore(t)
	initialProvider := &fakeProvider{}
	editedProvider := &fakeProvider{invoice: Invoice{ID: "inv-edited-provider"}}
	factoryCalls := 0
	m, err := NewWithProviderFactory(cfg, initialProvider, store, &fakeGranter{}, func(next Config) (Provider, error) {
		factoryCalls++
		if next.APIBaseURL != "https://edited.example" {
			t.Fatalf("factory received stale API base URL %q", next.APIBaseURL)
		}
		return editedProvider, nil
	})
	if err != nil {
		t.Fatalf("NewWithProviderFactory: %v", err)
	}

	updated := cfg
	updated.APIBaseURL = "https://edited.example"
	updated.PricePerMBMicroUSD = 2200
	updated.PollIntervalSeconds = 17
	inv, err := m.RequestInvoiceWithConfig(context.Background(), updated, "aa:bb:cc:dd:ee:49", 3*2200)
	if err != nil {
		t.Fatalf("RequestInvoiceWithConfig: %v", err)
	}
	if inv.ID != "inv-edited-provider" || factoryCalls != 1 {
		t.Fatalf("invoice=%q factory calls=%d, want edited provider and one rebuild", inv.ID, factoryCalls)
	}
	if creates, _, _ := initialProvider.counts(); creates != 0 {
		t.Fatalf("initial provider created %d invoices after endpoint edit", creates)
	}
	rec, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get from original store: %v", err)
	}
	if rec.AllotmentBytes != 3*BytesPerMB {
		t.Fatalf("allotment = %d, want 3 MB at the edited price", rec.AllotmentBytes)
	}
	if _, err := m.RequestInvoiceWithConfig(context.Background(), updated, "aa:bb:cc:dd:ee:50", 3*2200); !errors.Is(err, ErrInvoiceOpen) {
		t.Fatalf("second request error = %v, want ErrInvoiceOpen", err)
	}
	if factoryCalls != 1 {
		t.Fatalf("unchanged provider settings caused %d rebuilds, want 1", factoryCalls)
	}
}

// A live edit that moves state_file must not be applied to the running store:
// doing so would split payment history across two journals while the old one
// still holds open obligations.
func TestLiveConfigRefusesMovingTheDurableStore(t *testing.T) {
	m, p, g, store := newTestManager(t)
	p.setBalance(0)
	updated := testConfig(t)
	updated.StateFile = "/var/lib/tollgate/other-provider-state.json"

	if _, err := m.RequestInvoiceWithConfig(context.Background(), updated, "aa:bb:cc:dd:ee:51", 3*testPrice); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("RequestInvoiceWithConfig error = %v, want ErrInvalidConfig", err)
	}
	if creates, _, _ := p.counts(); creates != 0 {
		t.Fatalf("provider was called %d time(s) for a refused journal move", creates)
	}
	records, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(records) != 0 {
		t.Fatalf("refused journal move wrote %d record(s)", len(records))
	}
	expectGrants(t, g, 0)
}

// Reaching the active-store cap archives terminal history instead of refusing
// every future invoice. Granting and operator-action records are never evicted.
func TestStoreArchivesTerminalRecordsAtCap(t *testing.T) {
	s := mustStore(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	s.mu.Lock()
	for i := 0; i < maxStoreRecords; i++ {
		id := fmt.Sprintf("inv-cap-%03d", i)
		state := RecordGranted
		if i%2 == 1 {
			state = RecordExpired
		}
		switch i {
		case maxStoreRecords - 2:
			state = RecordGranting
		case maxStoreRecords - 1:
			state = RecordGrantFailed
		}
		s.data.Records[id] = Record{
			ID:                    id,
			CreatedAt:             now.Add(time.Duration(i) * time.Second),
			UpdatedAt:             now.Add(time.Duration(i) * time.Second),
			AmountMicroUSD:        testPrice,
			BalanceBeforeMicroUSD: 0,
			MacAddress:            "aa:bb:cc:dd:ee:ff",
			AllotmentBytes:        BytesPerMB,
			State:                 state,
		}
	}
	if err := s.persist(s.data, false); err != nil {
		s.mu.Unlock()
		t.Fatalf("seed full store: %v", err)
	}
	s.mu.Unlock()

	newRecord := Record{
		ID:             "inv-after-cap",
		AmountMicroUSD: testPrice,
		MacAddress:     "aa:bb:cc:dd:ee:01",
		AllotmentBytes: BytesPerMB,
		State:          RecordCreated,
	}
	if _, err := s.Create(newRecord); err != nil {
		t.Fatalf("Create at terminal-record cap: %v", err)
	}

	recs, err := s.List()
	if err != nil {
		t.Fatalf("List after prune: %v", err)
	}
	if len(recs) >= maxStoreRecords {
		t.Fatalf("active store still holds %d records after prune", len(recs))
	}
	for _, id := range []string{"inv-cap-510", "inv-cap-511"} {
		if _, err := s.Get(id); err != nil {
			t.Fatalf("non-archivable record %s disappeared: %v", id, err)
		}
	}
	oldest, err := s.Get("inv-cap-000")
	if err != nil || oldest.State != RecordGranted {
		t.Fatalf("archived granted record is not readable: record=%+v err=%v", oldest, err)
	}

	archivePath := s.archivePath(1)
	b, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	var archived snapshot
	if err := json.Unmarshal(b, &archived); err != nil {
		t.Fatalf("decode archive: %v", err)
	}
	if len(archived.Records) != storePruneReserve {
		t.Fatalf("archive holds %d records, want %d", len(archived.Records), storePruneReserve)
	}
	oldest, ok := archived.Records["inv-cap-000"]
	if !ok || oldest.State != RecordGranted {
		t.Fatalf("granted uniqueness history missing from archive: %+v", oldest)
	}
	if _, ok := archived.Records["inv-cap-510"]; ok {
		t.Fatal("granting record was archived")
	}
	if _, ok := archived.Records["inv-cap-511"]; ok {
		t.Fatal("operator-action record was archived")
	}
	st, err := os.Stat(archivePath)
	if err != nil {
		t.Fatalf("stat archive: %v", err)
	}
	if st.Mode().Perm() != 0600 {
		t.Fatalf("archive mode = %o, want 600", st.Mode().Perm())
	}

	// The uniqueness index is durable, not just an in-memory pruning detail.
	// Reusing an archived granted invoice ID could otherwise grant twice.
	if err := s.Close(); err != nil {
		t.Fatalf("Close before archive reopen: %v", err)
	}
	reopened, err := OpenStore(s.path)
	if err != nil {
		t.Fatalf("OpenStore with archive: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if got, err := reopened.Get("inv-cap-000"); err != nil || got.State != RecordGranted {
		t.Fatalf("Get archived grant after restart = %+v, %v", got, err)
	}
	duplicate := newRecord
	duplicate.ID = "inv-cap-000"
	if _, err := reopened.Create(duplicate); !errors.Is(err, ErrStoreRefused) {
		t.Fatalf("Create reusing archived granted ID error = %v, want ErrStoreRefused", err)
	}
}

// A cap made entirely of open/unresolved records is a real operator gate, not
// an invitation to evict payment obligations. No archive or new invoice may be
// produced until a human reconciles those records.
func TestStoreNeverPrunesOpenOrOperatorActionRecords(t *testing.T) {
	s := mustStore(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	states := []RecordState{RecordCreated, RecordCreditPending, RecordGranting, RecordGrantFailed}

	s.mu.Lock()
	for i := 0; i < maxStoreRecords; i++ {
		id := fmt.Sprintf("inv-obligation-%03d", i)
		state := states[i%len(states)]
		s.data.Records[id] = Record{
			ID:             id,
			CreatedAt:      now.Add(time.Duration(i) * time.Second),
			UpdatedAt:      now.Add(time.Duration(i) * time.Second),
			AmountMicroUSD: testPrice,
			MacAddress:     "aa:bb:cc:dd:ee:ff",
			AllotmentBytes: BytesPerMB,
			State:          state,
			Reason:         ReasonCreditUnresolved,
		}
	}
	if err := s.persist(s.data, false); err != nil {
		s.mu.Unlock()
		t.Fatalf("seed obligation store: %v", err)
	}
	s.mu.Unlock()

	before, err := s.List()
	if err != nil {
		t.Fatalf("List before refused create: %v", err)
	}
	if _, err := s.Create(Record{
		ID:             "inv-must-not-displace-obligations",
		AmountMicroUSD: testPrice,
		MacAddress:     "aa:bb:cc:dd:ee:01",
		AllotmentBytes: BytesPerMB,
		State:          RecordCreated,
	}); !errors.Is(err, ErrStoreRefused) {
		t.Fatalf("Create over payment obligations error = %v, want ErrStoreRefused", err)
	}
	after, err := s.List()
	if err != nil {
		t.Fatalf("List after refused create: %v", err)
	}
	if len(after) != len(before) || len(after) != maxStoreRecords {
		t.Fatalf("record count changed across refusal: before=%d after=%d", len(before), len(after))
	}
	if _, err := os.Lstat(s.archivePath(1)); !os.IsNotExist(err) {
		t.Fatalf("archive created for non-terminal obligations: %v", err)
	}
}
