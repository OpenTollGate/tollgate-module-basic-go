package providercredit

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// Test 1: happy path — invoice created, status Settled, balance delta equal to
// the amount → exactly one grant, state granted.
func TestHappyPathGrantsExactlyOnce(t *testing.T) {
	m, p, g, store := newTestManager(t)

	const mb = 10
	amount := amountForMB(mb)
	const mac = "aa:bb:cc:dd:ee:01"
	const before = 4_000_000

	p.setBalance(before)
	inv, err := m.RequestInvoice(context.Background(), mac, amount)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	if inv.ID == "" {
		t.Fatal("RequestInvoice returned an empty id")
	}

	rec, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.State != RecordCreated {
		t.Fatalf("state = %q, want created", rec.State)
	}
	if rec.BalanceBeforeMicroUSD != before {
		t.Fatalf("BalanceBeforeMicroUSD = %d, want %d", rec.BalanceBeforeMicroUSD, before)
	}
	wantBytes := mb * BytesPerMB
	if rec.AllotmentBytes != wantBytes {
		t.Fatalf("AllotmentBytes = %d, want %d", rec.AllotmentBytes, wantBytes)
	}

	p.setStatus("Settled")
	p.setBalance(before + amount)

	out, err := m.Poll(context.Background(), inv.ID)
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if out.State != RecordGranted || !out.AccessGranted {
		t.Fatalf("outcome = %+v, want granted", out)
	}
	expectGrants(t, g, 1)
	if got := g.calls()[0]; got.Mac != mac || got.Allotment != wantBytes {
		t.Fatalf("grant = %+v, want mac=%s allotment=%d", got, mac, wantBytes)
	}

	final, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get after grant: %v", err)
	}
	if final.State != RecordGranted {
		t.Fatalf("durable state = %q, want granted", final.State)
	}
}

// Test 2: a second poll of a granted record is a no-op returning the recorded
// allotment.
func TestSecondPollOfGrantedIsNoop(t *testing.T) {
	m, p, g, _ := newTestManager(t)
	const amount = 5 * testPrice
	const before = 1_000_000

	p.setBalance(before)
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:02", amount)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	p.setStatus("Settled")
	p.setBalance(before + amount)

	first := mustOutcome(t, m, inv.ID)
	if first.State != RecordGranted {
		t.Fatalf("first poll state = %q", first.State)
	}
	expectGrants(t, g, 1)

	_, statusCallsBefore, _ := p.counts()
	second := mustOutcome(t, m, inv.ID)
	expectGrants(t, g, 1)
	if second.State != RecordGranted || !second.AccessGranted {
		t.Fatalf("second poll = %+v, want granted", second)
	}
	if second.AllotmentBytes != first.AllotmentBytes {
		t.Fatalf("allotment changed on re-poll: %d then %d", first.AllotmentBytes, second.AllotmentBytes)
	}
	_, statusCallsAfter, _ := p.counts()
	if statusCallsAfter != statusCallsBefore {
		t.Fatalf("re-poll of a granted record called the provider %d more times",
			statusCallsAfter-statusCallsBefore)
	}
}

// Test 3: Settled but the balance delta is short → credit_pending, zero grants;
// a later poll with a sufficient delta grants exactly once.
func TestSettledWithShortDeltaWaitsForCredit(t *testing.T) {
	m, p, g, _ := newTestManager(t)
	const mb = 20
	const amount = mb * testPrice
	const before = 2_000_000

	p.setBalance(before)
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:03", amount)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}

	p.setStatus("Confirmed")
	p.setBalance(before + amount/2) // paid, but the credit has not landed

	pending := mustOutcome(t, m, inv.ID)
	if pending.State != RecordCreditPending {
		t.Fatalf("state = %q, want credit_pending", pending.State)
	}
	if pending.AccessGranted {
		t.Fatal("access granted while the credit was short")
	}
	if pending.Reason != ReasonCreditShort {
		t.Fatalf("reason = %q, want %q", pending.Reason, ReasonCreditShort)
	}
	expectGrants(t, g, 0)

	// A repeat poll while still short is not an error and still grants
	// nothing: credit_pending is a stable waiting state.
	again := mustOutcome(t, m, inv.ID)
	if again.State != RecordCreditPending || again.Reason != ReasonCreditShort {
		t.Fatalf("repeat poll = %+v, want credit_pending/credit_short", again)
	}
	expectGrants(t, g, 0)

	// Same invoice, credit now arrived in full.
	p.setBalance(before + amount)
	granted := mustOutcome(t, m, inv.ID)
	if granted.State != RecordGranted || !granted.AccessGranted {
		t.Fatalf("later poll = %+v, want granted", granted)
	}
	expectGrants(t, g, 1)
	if got := g.calls()[0].Allotment; got != mb*BytesPerMB {
		t.Fatalf("allotment = %d, want %d", got, mb*BytesPerMB)
	}
}

// Test 4: Expired → no grant, and a new invoice is permitted afterwards.
func TestExpiredDoesNotGrantAndFreesTheSlot(t *testing.T) {
	m, p, g, store := newTestManager(t)
	p.setBalance(0)

	first, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:04", 3*testPrice)
	if err != nil {
		t.Fatalf("first RequestInvoice: %v", err)
	}

	// While the first is open, a second is refused.
	if _, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:04", 3*testPrice); !errors.Is(err, ErrInvoiceOpen) {
		t.Fatalf("second RequestInvoice error = %v, want ErrInvoiceOpen", err)
	}

	p.setStatus("Expired")
	out := mustOutcome(t, m, first.ID)
	if out.State != RecordExpired {
		t.Fatalf("state = %q, want expired", out.State)
	}
	if out.AccessGranted {
		t.Fatal("an expired invoice granted access")
	}
	expectGrants(t, g, 0)

	// The expired record is retained for audit, never deleted.
	kept, err := store.Get(first.ID)
	if err != nil {
		t.Fatalf("expired record was not retained: %v", err)
	}
	if kept.State != RecordExpired {
		t.Fatalf("retained state = %q", kept.State)
	}

	p.invoice = Invoice{ID: "inv-second"}
	second, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:04", 3*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice after expiry: %v", err)
	}
	if second.ID != "inv-second" {
		t.Fatalf("second invoice id = %q", second.ID)
	}
}

// Test 5: an unknown status string is not paid and grants nothing.
func TestUnknownStatusBlocksAndNeverGrants(t *testing.T) {
	m, p, g, store := newTestManager(t)
	p.setBalance(0)
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:05", 2*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}

	p.setStatus("Weird")
	// Even with a balance that would satisfy the credit rule, an unknown state
	// must not be read as success.
	p.setBalance(10 * testPrice)

	out, err := m.Poll(context.Background(), inv.ID)
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if out.State != RecordCreated {
		t.Fatalf("state = %q, want created (unchanged)", out.State)
	}
	if out.AccessGranted {
		t.Fatal("unknown status granted access")
	}
	expectGrants(t, g, 0)

	rec, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.State != RecordCreated || rec.Reason != "" {
		t.Fatalf("record changed: state=%q reason=%q", rec.State, rec.Reason)
	}
}

// Test 5b: the normalisation table itself — every unknown value is unnormalised.
func TestNormalizeStateTable(t *testing.T) {
	cases := []struct {
		in   string
		want ProviderState
		ok   bool
	}{
		{"New", StateNew, true},
		{"Processing", StateProcessing, true},
		{"Settled", StateSettled, true},
		{"Confirmed", StateConfirmed, true},
		{"Expired", StateExpired, true},
		{"Invalid", StateInvalid, true},
		{" settled ", StateSettled, true},
		{"Weird", "", false},
		{"", "", false},
		{"paid", "", false},
		{"SETTLED ", StateSettled, true},
	}
	for _, c := range cases {
		got, ok := NormalizeState(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("NormalizeState(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
	// Unknown values must never report Paid.
	if unknown, _ := NormalizeState("Weird"); unknown.Paid() {
		t.Fatal("an unknown state reported Paid")
	}
}

// Test 6: provider 500 / timeout on create → ErrProviderUnavailable with no
// record left open.
func TestCreateFailureLeavesNothingOpen(t *testing.T) {
	m, p, g, store := newTestManager(t)
	p.setBalance(0)
	p.setCreateErr(errBoom)

	if _, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:06", 4*testPrice); err == nil {
		t.Fatal("RequestInvoice succeeded with a failing provider")
	}

	recs, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("store holds %d records after a failed create: %v", len(recs), recs)
	}
	if _, open, err := store.OpenRecord(); err != nil || open {
		t.Fatalf("an open record survived a failed create: open=%v err=%v", open, err)
	}
	expectGrants(t, g, 0)

	// A balance failure is equally non-committal: no invoice is requested.
	p2 := &fakeProvider{balanceErr: ErrProviderUnavailable}
	m2, err := New(testConfig(t), p2, mustStore(t), &fakeGranter{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := m2.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:06", 4*testPrice); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("balance failure error = %v, want ErrProviderUnavailable", err)
	}
	if create, _, _ := p2.counts(); create != 0 {
		t.Fatalf("create called %d times after a balance failure", create)
	}
}

// Test 7: provider unreachable during poll → no grant and the record is
// unchanged (fail closed).
func TestPollWithUnreachableProviderChangesNothing(t *testing.T) {
	m, p, g, store := newTestManager(t)
	p.setBalance(0)
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:07", 6*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	beforeRec, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	p.setStatusErr(ErrProviderUnavailable)
	out, err := m.Poll(context.Background(), inv.ID)
	if err == nil {
		t.Fatal("Poll succeeded with an unreachable provider")
	}
	if out.State != RecordCreated || out.AccessGranted {
		t.Fatalf("outcome = %+v, want unchanged created", out)
	}
	expectGrants(t, g, 0)

	afterRec, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get after failed poll: %v", err)
	}
	if afterRec.State != beforeRec.State || !afterRec.UpdatedAt.Equal(beforeRec.UpdatedAt) {
		t.Fatalf("record changed on a failed poll: %+v -> %+v", beforeRec, afterRec)
	}

	// Balance read failing after a settled status is also fail-closed.
	p.setStatus("Settled")
	p.setBalanceErr(ErrProviderUnavailable)
	if _, err := m.Poll(context.Background(), inv.ID); err == nil {
		t.Fatal("Poll succeeded with an unreachable balance endpoint")
	}
	expectGrants(t, g, 0)
	stillCreated, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stillCreated.State != RecordCreated {
		t.Fatalf("state = %q, want created", stillCreated.State)
	}
}

// Test 8: restart simulation — a durable record in "granting" is reported as
// grant_failed/unresolved_grant and never re-granted.
func TestRestartOverGrantingFailsClosed(t *testing.T) {
	m, p, g, store := newTestManager(t)
	p.setBalance(0)
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:08", 7*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}

	// Simulate the crash: the previous process wrote "granting" durably and
	// died before it could record the outcome.
	if _, err := store.Advance(inv.ID, RecordCreated, RecordGranting, nil); err != nil {
		t.Fatalf("Advance to granting: %v", err)
	}

	// A restart opens the same state file. Closing the first store is the
	// simulation of the process exiting and releasing its writer lock.
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := OpenStore(store.path)
	if err != nil {
		t.Fatalf("OpenStore after restart: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	m2, err := New(testConfig(t), p, reopened, g)
	if err != nil {
		t.Fatalf("New after restart: %v", err)
	}

	out := mustOutcome(t, m2, inv.ID)
	if out.State != RecordGrantFailed {
		t.Fatalf("state = %q, want grant_failed", out.State)
	}
	if out.Reason != ReasonUnresolvedGrant {
		t.Fatalf("reason = %q, want %q", out.Reason, ReasonUnresolvedGrant)
	}
	if out.AccessGranted {
		t.Fatal("an unresolved grant reported access granted")
	}
	if !out.OperatorAction {
		t.Fatal("unresolved_grant did not surface an operator action")
	}
	expectGrants(t, g, 0)

	// Polling again must stay a no-op, not a late grant.
	mustOutcome(t, m2, inv.ID)
	expectGrants(t, g, 0)
}

// Test 8b: a "granting" record left by a restart must not block sales forever.
// The next invoice request reconciles it to grant_failed/unresolved_grant with
// zero grants, then proceeds.
func TestUnresolvedGrantIsReconciledOnNextRequest(t *testing.T) {
	m, p, g, store := newTestManager(t)
	p.setBalance(0)
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:08", 7*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	if _, err := store.Advance(inv.ID, RecordCreated, RecordGranting, nil); err != nil {
		t.Fatalf("Advance: %v", err)
	}

	p.invoice = Invoice{ID: "inv-after-unresolved"}
	if _, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:0d", 3*testPrice); err != nil {
		t.Fatalf("RequestInvoice after an unresolved grant: %v", err)
	}
	expectGrants(t, g, 0)

	old, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if old.State != RecordGrantFailed || old.Reason != ReasonUnresolvedGrant {
		t.Fatalf("reconciled record = %+v, want grant_failed/unresolved_grant", old)
	}
}

// Test 9: single-flight — two concurrent RequestInvoice calls produce exactly
// one provider create and one ErrInvoiceOpen.
func TestConcurrentRequestInvoiceIsSingleFlight(t *testing.T) {
	m, p, g, _ := newTestManager(t)
	p.setBalance(0)

	const callers = 8
	var wg sync.WaitGroup
	results := make([]error, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, results[i] = m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:09", 10*testPrice)
		}(i)
	}
	close(start)
	wg.Wait()

	created, refused := 0, 0
	for i, err := range results {
		switch {
		case err == nil:
			created++
		case errors.Is(err, ErrInvoiceOpen):
			refused++
		default:
			t.Fatalf("caller %d got an unexpected error: %v", i, err)
		}
	}
	if created != 1 {
		t.Fatalf("successful creates = %d, want 1", created)
	}
	if refused != callers-1 {
		t.Fatalf("ErrInvoiceOpen count = %d, want %d", refused, callers-1)
	}
	if calls, _, _ := p.counts(); calls != 1 {
		t.Fatalf("provider CreateInvoice calls = %d, want 1", calls)
	}
	expectGrants(t, g, 0)
}

// Test 9b: a granted record does not hold the single-flight slot, so the next
// customer can buy.
func TestGrantedRecordFreesTheSlot(t *testing.T) {
	m, p, _, _ := newTestManager(t)
	p.setBalance(0)
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:0a", 2*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	p.setStatus("Settled")
	p.setBalance(2 * testPrice)
	if out := mustOutcome(t, m, inv.ID); out.State != RecordGranted {
		t.Fatalf("state = %q", out.State)
	}
	p.invoice = Invoice{ID: "inv-next"}
	if _, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:0b", 2*testPrice); err != nil {
		t.Fatalf("RequestInvoice after grant: %v", err)
	}
}

// Test 9c: a grant error moves the record to grant_failed and reports it.
func TestGrantErrorMovesToGrantFailed(t *testing.T) {
	m, p, g, store := newTestManager(t)
	p.setBalance(0)
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:0c", 8*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	p.setStatus("Settled")
	p.setBalance(8 * testPrice)
	g.setErr(errBoom)

	if _, err := m.Poll(context.Background(), inv.ID); !errors.Is(err, ErrGrantFailed) {
		t.Fatalf("Poll error = %v, want ErrGrantFailed", err)
	}
	rec, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.State != RecordGrantFailed || rec.Reason != ReasonGrantError {
		t.Fatalf("record = %+v, want grant_failed/grant_error", rec)
	}

	// A later poll must not retry the grant automatically.
	out := mustOutcome(t, m, inv.ID)
	if out.State != RecordGrantFailed || out.AccessGranted {
		t.Fatalf("outcome after failure = %+v", out)
	}
	expectGrants(t, g, 0)
}

// Test 9d: amount and identity refusals never reach the provider.
func TestRequestInvoiceRefusals(t *testing.T) {
	m, p, _, _ := newTestManager(t)
	p.setBalance(0)

	if _, err := m.RequestInvoice(context.Background(), "  ", 5*testPrice); !errors.Is(err, ErrMacRequired) {
		t.Fatalf("empty mac error = %v", err)
	}
	if _, err := m.RequestInvoice(context.Background(), "aa:bb", 1); !errors.Is(err, ErrAmountOutOfRange) {
		t.Fatalf("tiny amount error = %v", err)
	}
	if _, err := m.RequestInvoice(context.Background(), "aa:bb", 20_000_001); !errors.Is(err, ErrAmountOutOfRange) {
		t.Fatalf("large amount error = %v", err)
	}
	if calls, _, _ := p.counts(); calls != 0 {
		t.Fatalf("provider called %d times for refused requests", calls)
	}
	_ = m
}
