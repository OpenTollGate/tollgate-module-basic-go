package paymentjournal

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// openJournal opens a store in a nested temp dir. The parent must be syncable, so a bare
// t.TempDir() is not enough (see the note in the other tests here).
func openJournal(t *testing.T) *Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "journal")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// fill writes n records and returns the ids, oldest first.
func fill(t *testing.T, s *Store, n int, prefix string) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		op, err := s.Prepare(Operation{
			ID:         fmt.Sprintf("%s-%05d", prefix, i),
			WalletID:   "w",
			Direction:  Incoming,
			AmountMSat: 1000,
			Recipient:  "r",
			Request:    []byte("x"),
		}, Budget{})
		if err != nil {
			t.Fatalf("prepare %s-%d: %v", prefix, i, err)
		}
		ids = append(ids, op.ID)
	}
	return ids
}

// fillSettleable writes n INCOMING records that can actually reach Paid, by walking the path the
// store requires: Prepare has no hash, so the invoice is bound afterwards with BindInvoice
// (Submitted -> Awaiting), and only then can Awaiting -> Paid happen. `fill` cannot reach Paid
// at all, so a test using it would be asserting about a state the store can never enter.
func fillSettleable(t *testing.T, s *Store, n int, prefix string) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		op, err := s.Prepare(Operation{
			ID:         fmt.Sprintf("%s-%05d", prefix, i),
			WalletID:   "w",
			Direction:  Incoming,
			AmountMSat: 1000,
			Recipient:  "r",
			Request:    []byte("x"),
		}, Budget{})
		if err != nil {
			t.Fatalf("prepare %s-%d: %v", prefix, i, err)
		}
		if _, err := s.Advance(op.ID, op.Version, Submitted, 0); err != nil {
			t.Fatalf("submit %s: %v", op.ID, err)
		}
		if _, err := s.BindInvoice(op.ID, 2, fmt.Sprintf("%064x", i+1),
			[]byte(fmt.Sprintf("lnbc10u1p%040x", i+1))); err != nil {
			t.Fatalf("bind invoice %s: %v", op.ID, err)
		}
		ids = append(ids, op.ID)
	}
	return ids
}

// THE WHOLE POINT: pruning finished records gives the journal its lifetime back.
//
// Before this, a caller that journalled one record per unit of business stopped being able to
// record anything after maxRecords units — permanently, with no adversary involved. This test
// does the smallest thing that proves the fix: fill to the cap, prove the refusal, retire the
// records, prune, and prove a NEW record is accepted. That last step is the one that failed
// before.
func TestPruneFreesCapacityForNewWork(t *testing.T) {
	s := openJournal(t)
	ids := fill(t, s, maxRecords, "sale")

	// At the cap: refused, as it always was.
	if _, err := s.Prepare(Operation{
		ID: "blocked", WalletID: "w", Direction: Incoming,
		AmountMSat: 1000, Recipient: "r", Request: []byte("x"),
	}, Budget{}); err == nil {
		t.Fatal("journal accepted a record at its cap — the bound does not bind, so this test proves nothing")
	}

	// Retire every record to a terminal state, as a real caller eventually does.
	for _, id := range ids {
		op, err := s.Get(id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if _, err := s.Advance(id, op.Version, Failed, 0); err != nil {
			t.Fatalf("retire %s: %v", id, err)
		}
	}

	// Nothing frees until the retention policy runs: retiring alone was never enough, which is
	// the "settlement frees nothing" finding this store earned.
	if _, err := s.Prepare(Operation{
		ID: "still-blocked", WalletID: "w", Direction: Incoming,
		AmountMSat: 1000, Recipient: "r", Request: []byte("x"),
	}, Budget{}); err == nil {
		t.Fatal("a terminal state freed a slot by itself; if that is now true, this test is stale and the ADR is wrong")
	}

	dropped, err := s.Prune(Retention{KeepFor: time.Hour}, time.Now().Add(2*time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if dropped != maxRecords {
		t.Fatalf("pruned %d records, want %d", dropped, maxRecords)
	}

	// The point of the whole exercise.
	if _, err := s.Prepare(Operation{
		ID: "after-prune", WalletID: "w", Direction: Incoming,
		AmountMSat: 1000, Recipient: "r", Request: []byte("x"),
	}, Budget{}); err != nil {
		t.Fatalf("journal still refuses new work after pruning terminal records: %v", err)
	}
}

// AN IN-FLIGHT RECORD MUST NEVER BE RECLAIMED. Age is not progress.
//
// These states are what reconciliation and duplicate-suppression read. Dropping one re-opens a
// money move for a second attempt — the exact failure this store exists to prevent. The policy
// must refuse to touch them no matter how old they are.
func TestPruneNeverDropsAnInFlightRecord(t *testing.T) {
	s := openJournal(t)
	ids := fill(t, s, 6, "op")

	// Move each into a distinct non-terminal state that a real caller can reach.
	type want struct {
		id string
		st State
	}
	// op-00000 stays Prepared (never submitted).
	if _, err := s.Advance(ids[1], 1, Submitted, 0); err != nil { // op-00001 -> Submitted
		t.Fatalf("submit: %v", err)
	}
	if _, err := s.Advance(ids[2], 1, Submitted, 0); err != nil { // op-00002 -> Submitted -> Unknown
		t.Fatalf("submit: %v", err)
	}
	if _, err := s.Advance(ids[2], 2, Unknown, 0); err != nil {
		t.Fatalf("mark unknown: %v", err)
	}

	inFlight := []want{
		{ids[0], Prepared},
		{ids[1], Submitted},
		{ids[2], Unknown},
	}
	// The rest go terminal and SHOULD be pruned, so the test also shows the policy is not
	// simply refusing to do anything.
	for _, id := range ids[3:] {
		op, err := s.Get(id)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if _, err := s.Advance(id, op.Version, Failed, 0); err != nil {
			t.Fatalf("retire: %v", err)
		}
	}

	// Prune with a cutoff far in the future: everything is "old enough".
	if _, err := s.Prune(Retention{KeepFor: time.Nanosecond}, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}

	for _, w := range inFlight {
		op, err := s.Get(w.id)
		if err != nil {
			t.Fatalf("in-flight record %s (%s) was DROPPED by prune: %v", w.id, w.st, err)
		}
		if op.State != w.st {
			t.Fatalf("in-flight record %s is now %q, want %q", w.id, op.State, w.st)
		}
	}
	// And the terminal ones really are gone.
	for _, id := range ids[3:] {
		if _, err := s.Get(id); err == nil {
			t.Fatalf("terminal record %s survived a prune that should have reclaimed it", id)
		}
	}
}

// PruneSettled is the opt-in that must be given explicitly before settled money is dropped.
//
// It reclaims Completed — the move happened and every local follow-up is done — but NOT Paid,
// which is still an unfinished obligation: an incoming Paid still owes GrantPending -> Completed.
// A caller whose settled record is the sole proof of a completed sale cannot afford to forget
// it; the safe default reclaims only definitively-failed work. This test pins both directions of
// the opt-in: Completed goes, Paid stays.
func TestPruneSettledDropsCompletedButKeepsPaid(t *testing.T) {
	s := openJournal(t)
	ids := fillSettleable(t, s, 4, "settled")

	// paid, completed, failed, failed — following the transitions the store actually allows.
	// fillSettleable leaves each record in Awaiting with a bound invoice.
	steps := []struct {
		id  string
		seq []State
	}{
		{ids[0], []State{Paid}},
		{ids[1], []State{Paid, GrantPending, Completed}},
		{ids[2], []State{Failed}},
		{ids[3], []State{Failed}},
	}
	for _, st := range steps {
		ver := uint64(3) // Prepare=1, Submitted=2, BindInvoice=3
		for _, next := range st.seq {
			if _, err := s.Advance(st.id, ver, next, 0); err != nil {
				t.Fatalf("advance %s -> %s: %v", st.id, next, err)
			}
			ver++
		}
	}

	if _, err := s.Prune(Retention{KeepFor: time.Nanosecond, PruneSettled: true}, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}

	if _, err := s.Get(ids[1]); err == nil {
		t.Fatalf("PruneSettled kept Completed record %s after the caller explicitly asked to reclaim it", ids[1])
	}
	for _, id := range ids[2:] {
		if _, err := s.Get(id); err == nil {
			t.Fatalf("PruneSettled kept definitively-failed record %s; that is always reclaimable", id)
		}
	}
	// Paid is an unfinished obligation (it still owes GrantPending -> Completed), so even an
	// explicit opt-in must not erase it.
	if _, err := s.Get(ids[0]); err != nil {
		t.Fatalf("PruneSettled reclaimed a Paid record (%v); Paid is unfinished, not settled", err)
	}
}

// A POLICY THAT DOES NOT SAY WHAT TO DO WITH SETTLED RECORDS MUST KEEP THEM.
//
// Money that settled is the one record a caller cannot reconstruct: the note is spent, the
// issuer's confirmation came and went, and this journal is the only local proof the sale
// happened. "I did not configure retention carefully" must therefore reclaim only work that
// definitively did not happen — never a settled sale.
//
// This is a regression fence, not a preference. The first revision of this policy documented
// "the default keeps settled records — silence gets the safe behaviour" while the zero value
// did the opposite: a false KeepSettled reclaimed Paid and Completed. A caller writing the
// obvious `Retention{KeepFor: time.Hour}` after reading that doc silently deleted settled
// sales, and TestPruneDisabledByDefault could not catch it because a zero KeepFor short-
// circuits before the reclaim decision is ever reached.
func TestPruneDefaultPolicySparesSettledRecords(t *testing.T) {
	s := openJournal(t)
	ids := fillSettleable(t, s, 3, "silence")

	// One Paid (settled at the issuer), one Completed (sale granted), one Failed
	// (definitively did not happen). The first two are the only local proof of money.
	steps := []struct {
		id  string
		seq []State
	}{
		{ids[0], []State{Paid}},
		{ids[1], []State{Paid, GrantPending, Completed}},
		{ids[2], []State{Failed}},
	}
	for _, st := range steps {
		ver := uint64(3) // Prepare=1, Submitted=2, BindInvoice=3
		for _, next := range st.seq {
			if _, err := s.Advance(st.id, ver, next, 0); err != nil {
				t.Fatalf("advance %s -> %s: %v", st.id, next, err)
			}
			ver++
		}
	}

	// The shape a caller writes when it has read the docs and only wants the cap bounded.
	// Silence must mean "keep what settled", so PruneSettled is deliberately left unset.
	if _, err := s.Prune(Retention{KeepFor: time.Nanosecond}, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}

	for _, id := range ids[:2] {
		if _, err := s.Get(id); err != nil {
			t.Fatalf("the default policy reclaimed settled record %s (%v); silence must keep money", id, err)
		}
	}
	if _, err := s.Get(ids[2]); err == nil {
		t.Fatalf("the default policy kept definitively-failed record %s; that is the one thing it may reclaim", ids[2])
	}
}

// Retiring a record to Failed is what frees capacity under the default policy, which is how a
// caller actually recovers a full journal without opting into forgetting settled sales.
func TestPruneDefaultPolicyStillFreesCapacity(t *testing.T) {
	s := openJournal(t)
	ids := fill(t, s, maxRecords, "sale")

	for _, id := range ids {
		op, err := s.Get(id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if _, err := s.Advance(id, op.Version, Failed, 0); err != nil {
			t.Fatalf("retire %s: %v", id, err)
		}
	}

	dropped, err := s.Prune(Retention{KeepFor: time.Hour}, time.Now().Add(2*time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if dropped != maxRecords {
		t.Fatalf("pruned %d failed records, want %d", dropped, maxRecords)
	}
	if _, err := s.Prepare(Operation{
		ID: "after-default-prune", WalletID: "w", Direction: Incoming,
		AmountMSat: 1000, Recipient: "r", Request: []byte("x"),
	}, Budget{}); err != nil {
		t.Fatalf("journal still refuses new work after pruning failed records: %v", err)
	}
}

// A PRUNE MUST RECLAIM WHAT IT CAN, NOT REFUSE BECAUSE OF ONE BUSY RECORD.
//
// A live journal has in-flight operations at essentially all times — a sale being
// submitted, a payment awaiting settlement. If any one of them makes Prune abort, the
// pruner can never run, and the cap this PR exists to bound goes back to being a lifetime
// limit. The refusal guard must skip a busy record, not fail the whole call.
func TestPruneSkipsInFlightRecordsInsteadOfRefusing(t *testing.T) {
	s := openJournal(t)
	ids := fillSettleable(t, s, 3, "mixed")

	// settled-00000 -> Paid (unfinished: still owes a grant, must survive untouched)
	// settled-00001 -> stays Awaiting (in flight, must survive untouched)
	// settled-00002 -> Failed (always reclaimable)
	ver := uint64(3)
	if _, err := s.Advance(ids[0], ver, Paid, 0); err != nil {
		t.Fatalf("advance to Paid: %v", err)
	}
	if _, err := s.Advance(ids[2], ver, Failed, 0); err != nil {
		t.Fatalf("advance to Failed: %v", err)
	}

	dropped, err := s.Prune(Retention{KeepFor: time.Nanosecond, PruneSettled: true}, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("Prune refused because one record was in flight (%v); it must skip that record and reclaim the rest", err)
	}
	if dropped != 1 {
		t.Fatalf("pruned %d records, want 1 (the Failed one; Paid still owes a grant and the Awaiting record is in flight)", dropped)
	}

	if _, err := s.Get(ids[0]); err != nil {
		t.Fatalf("PruneSettled reclaimed a Paid record (%v); it is unfinished, not settled", err)
	}
	if _, err := s.Get(ids[2]); err == nil {
		t.Fatalf("Failed record should always be reclaimable")
	}
	if _, err := s.Get(ids[1]); err != nil {
		t.Fatalf("the in-flight record was reclaimed (%v); age is not progress", err)
	}
}

// The default policy must behave the same way: a busy record is skipped, not fatal.
func TestPruneDefaultPolicySkipsInFlightRecords(t *testing.T) {
	s := openJournal(t)
	ids := fillSettleable(t, s, 2, "busy")

	// busy-00000 stays Awaiting (in flight); busy-00001 -> Failed (reclaimable).
	ver := uint64(3)
	if _, err := s.Advance(ids[1], ver, Failed, 0); err != nil {
		t.Fatalf("advance to Failed: %v", err)
	}

	dropped, err := s.Prune(Retention{KeepFor: time.Nanosecond}, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("Prune refused because one record was in flight (%v)", err)
	}
	if dropped != 1 {
		t.Fatalf("pruned %d records, want 1", dropped)
	}
	if _, err := s.Get(ids[0]); err != nil {
		t.Fatalf("the in-flight record was reclaimed (%v)", err)
	}
}

// A POLICY'S CAP MUST BE ENFORCED WHERE RECORDS ARE ADMITTED, NOT ONLY WHERE THEY ARE PRUNED.
//
// Retention is handed to Prune, but Prepare is what refuses at the cap, and it never received
// the policy — so MaxRecords was unreachable and the documented "a caller may lower it" was
// untrue. These tests pin the contract the field advertises.
func TestRetentionCapRefusesRatherThanClamps(t *testing.T) {
	s := openJournal(t)

	// Raising past the format ceiling must be a refusal, never a silent clamp: a clamped bound
	// would make the caller's configured limit a lie.
	if err := s.SetRetention(Retention{MaxRecords: maxRecords + 1}); err == nil {
		t.Fatalf("SetRetention accepted MaxRecords above the %d format ceiling; that must be refused", maxRecords)
	}
	// A negative/zero cap is not a policy, it is an omission: rejected rather than defaulted.
	if err := s.SetRetention(Retention{MaxRecords: -1}); err == nil {
		t.Fatalf("SetRetention accepted a negative MaxRecords")
	}
	// The advertised range must work.
	if err := s.SetRetention(Retention{MaxRecords: 2}); err != nil {
		t.Fatalf("SetRetention rejected a valid cap of 2: %v", err)
	}
}

func TestRetentionCapBoundsPrepare(t *testing.T) {
	s := openJournal(t)
	if err := s.SetRetention(Retention{MaxRecords: 2}); err != nil {
		t.Fatalf("SetRetention: %v", err)
	}
	fill(t, s, 2, "capped")

	// The lowered cap binds at admission, which is the whole point of the field.
	if _, err := s.Prepare(Operation{
		ID: "over-cap", WalletID: "w", Direction: Incoming,
		AmountMSat: 1000, Recipient: "r", Request: []byte("x"),
	}, Budget{}); err == nil {
		t.Fatalf("Prepare accepted a record past the configured cap of 2")
	}

	// And it is reported, so a caller can warn before the refusal rather than after it.
	used, limit, err := s.Capacity()
	if err != nil {
		t.Fatalf("Capacity: %v", err)
	}
	if used != 2 || limit != 2 {
		t.Fatalf("Capacity = (%d, %d), want (2, 2)", used, limit)
	}
}

// Prune must not reclaim a record the cap it is paired with still needs. Lowering the cap does
// not make settled records prunable.
func TestRetentionCapDoesNotAffectWhoIsReclaimable(t *testing.T) {
	s := openJournal(t)
	if err := s.SetRetention(Retention{MaxRecords: 8}); err != nil {
		t.Fatalf("SetRetention: %v", err)
	}
	ids := fillSettleable(t, s, 2, "capkeep")
	ver := uint64(3)
	if _, err := s.Advance(ids[0], ver, Paid, 0); err != nil {
		t.Fatalf("advance to Paid: %v", err)
	}

	// Default policy: settled records survive regardless of the cap.
	if _, err := s.Prune(Retention{KeepFor: time.Nanosecond}, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if _, err := s.Get(ids[0]); err != nil {
		t.Fatalf("a lowered cap made a settled record reclaimable (%v)", err)
	}
}

// A LOWERED BOUND GATES ADMISSION; IT MUST NEVER DESTROY WHAT IS ALREADY RECORDED.
//
// Re-opening a journal under a smaller cap is an operator action, not a migration. Records
// already on disk are money that already moved, so they must all survive and stay readable —
// the bound simply refuses new admissions until pruning brings the journal back under it.
func TestLoweredBoundKeepsExistingRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "journal")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ids := fill(t, s, 8, "pre")
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	low, err := OpenWithRetention(dir, Retention{MaxRecords: 2})
	if err != nil {
		t.Fatalf("re-open under a lower bound: %v", err)
	}
	defer func() { _ = low.Close() }()

	used, limit, err := low.Capacity()
	if err != nil {
		t.Fatalf("capacity: %v", err)
	}
	if used != 8 || limit != 2 {
		t.Fatalf("Capacity = (%d, %d), want (8, 2): the bound moved, the records did not", used, limit)
	}

	// Every record that was already there is still readable.
	for _, id := range ids {
		if _, err := low.Get(id); err != nil {
			t.Fatalf("record %s lost after lowering the bound: %v", id, err)
		}
	}

	// Admission is refused, because the journal is already over its new bound.
	if _, err := low.Prepare(Operation{
		ID: "post-lower", WalletID: "w", Direction: Incoming,
		AmountMSat: 1000, Recipient: "r", Request: []byte("x"),
	}, Budget{}); err == nil {
		t.Fatalf("Prepare admitted a record while the journal exceeded its new bound")
	}
}

// A record younger than the retention window is untouched, so a caller can still read back
// what it just did.
func TestPruneLeavesRecentTerminalRecordsAlone(t *testing.T) {
	s := openJournal(t)
	ids := fill(t, s, 2, "recent")
	op, _ := s.Get(ids[0])
	if _, err := s.Advance(ids[0], op.Version, Failed, 0); err != nil {
		t.Fatalf("retire: %v", err)
	}

	dropped, err := s.Prune(Retention{KeepFor: time.Hour}, time.Now())
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if dropped != 0 {
		t.Fatalf("pruned %d recent records, want 0", dropped)
	}
	if _, err := s.Get(ids[0]); err != nil {
		t.Fatalf("recent terminal record was dropped: %v", err)
	}
}

// Zero KeepFor is the current behaviour: prune nothing. Silence must not reclaim anything.
func TestPruneDisabledByDefault(t *testing.T) {
	s := openJournal(t)
	ids := fill(t, s, 2, "keep")
	op, _ := s.Get(ids[0])
	if _, err := s.Advance(ids[0], op.Version, Failed, 0); err != nil {
		t.Fatalf("retire: %v", err)
	}
	dropped, err := s.Prune(Retention{}, time.Now().Add(1000*time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if dropped != 0 {
		t.Fatalf("a zero KeepFor pruned %d records; silence must reclaim nothing", dropped)
	}
}

// The pruned journal must still be a valid file: reopening it must work, and the surviving
// records must still be readable. A "prune" that corrupts the store would be worse than the cap.
func TestPrunedJournalReopensAndKeepsSurvivors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "journal")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ids := fill(t, s, 3, "mix")
	// Make the middle one in flight and the other two terminal.
	op1, _ := s.Get(ids[1])
	if _, err := s.Advance(ids[1], op1.Version, Submitted, 0); err != nil {
		t.Fatalf("submit: %v", err)
	}
	for _, id := range []string{ids[0], ids[2]} {
		op, _ := s.Get(id)
		if _, err := s.Advance(id, op.Version, Failed, 0); err != nil {
			t.Fatalf("retire: %v", err)
		}
	}
	if _, err := s.Prune(Retention{KeepFor: time.Nanosecond}, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	re, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen after prune: %v (a prune that makes the journal unreadable is worse than the cap)", err)
	}
	defer func() { _ = re.Close() }()

	if _, err := re.Get(ids[1]); err != nil {
		t.Fatalf("surviving in-flight record is gone after reopen: %v", err)
	}
	for _, id := range []string{ids[0], ids[2]} {
		if _, err := re.Get(id); err == nil {
			t.Fatalf("pruned record %s came back after reopen", id)
		}
	}
}

// Capacity distinguishes a journal full of finished work (prunable, benign) from one whose
// slots are all held by operations that never resolved (a real wedge pruning cannot fix).
func TestCapacityAndOldestInFlightDistinguishTheTwoFullJournals(t *testing.T) {
	s := openJournal(t)
	fill(t, s, 3, "cap")

	used, limit, err := s.Capacity()
	if err != nil {
		t.Fatalf("capacity: %v", err)
	}
	if used != 3 || limit != maxRecords {
		t.Fatalf("capacity = %d/%d, want 3/%d", used, limit, maxRecords)
	}

	// All Prepared => all in flight => a wedge.
	oldest, ok, err := s.OldestInFlight()
	if err != nil {
		t.Fatalf("oldest in flight: %v", err)
	}
	if !ok {
		t.Fatal("a journal of Prepared records reports nothing in flight")
	}
	if oldest.ID == "" {
		t.Fatal("oldest in-flight record has no id")
	}
}

// PAID IS NOT TERMINAL, SO IT MUST STILL COUNT AS IN FLIGHT.
//
// A Paid record is an unfinished obligation: an incoming Paid still owes a grant, an outgoing
// Paid still owes a completion. Reporting it as "not in flight" hid that obligation from the
// wedge detector — a journal whose slots were all held by Paid grants that never completed
// looked benign. This pins that OldestInFlight surfaces a Paid record.
func TestPaidRecordIsVisibleToOldestInFlight(t *testing.T) {
	s := openJournal(t)
	ids := fillSettleable(t, s, 1, "owed")
	ver := uint64(3) // Prepare=1, Submitted=2, BindInvoice=3
	if _, err := s.Advance(ids[0], ver, Paid, 0); err != nil {
		t.Fatalf("advance to Paid: %v", err)
	}

	op, ok, err := s.OldestInFlight()
	if err != nil {
		t.Fatalf("oldest in flight: %v", err)
	}
	if !ok {
		t.Fatal("a journal holding a Paid record that still owes a grant reports nothing in flight")
	}
	if op.ID != ids[0] || op.State != Paid {
		t.Fatalf("OldestInFlight = %s (%s), want the Paid record %s", op.ID, op.State, ids[0])
	}
}

// PAID MUST SURVIVE AN OPT-IN PRUNE AND A REOPEN.
//
// The obligation a Paid record carries is durable: after the caller opts into PruneSettled and
// the journal is reopened, the record (and the grant it still owes) must still be there. The
// previous terminal classification deleted it, erasing the only local proof of the obligation.
func TestPaidSurvivesOptInPruneAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "journal")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ids := fillSettleable(t, s, 2, "owed")
	ver := uint64(3) // Prepare=1, Submitted=2, BindInvoice=3
	if _, err := s.Advance(ids[0], ver, Paid, 0); err != nil {
		t.Fatalf("advance to Paid: %v", err)
	}
	if _, err := s.Advance(ids[1], ver, Failed, 0); err != nil {
		t.Fatalf("advance to Failed: %v", err)
	}

	dropped, err := s.Prune(Retention{KeepFor: time.Nanosecond, PruneSettled: true}, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if dropped != 1 {
		t.Fatalf("pruned %d records, want 1 (the Failed one; Paid still owes a grant)", dropped)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	re, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = re.Close() }()

	got, err := re.Get(ids[0])
	if err != nil {
		t.Fatalf("the Paid record that still owed a grant is gone after opt-in prune and reopen: %v", err)
	}
	if got.State != Paid {
		t.Fatalf("reopened record is %q, want Paid", got.State)
	}
	if _, err := re.Get(ids[1]); err == nil {
		t.Fatalf("the Failed record survived an opt-in prune that should have reclaimed it")
	}
}
