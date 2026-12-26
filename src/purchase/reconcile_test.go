package purchase

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A reconciler answers the one question the journal cannot: what became of a
// token whose purchase outcome was never learned.
type fakeReconciler struct {
	kind  Kind
	seen  []string
	err   error
	calls int
}

func (f *fakeReconciler) Reconcile(_ context.Context, in Intent) (Outcome, error) {
	f.calls++
	f.seen = append(f.seen, in.ID)
	if f.err != nil {
		return Outcome{}, f.err
	}
	return Outcome{Kind: f.kind, Package: "pkg-1", Detail: "from the exit"}, nil
}

// reconciledJournal seeds a journal whose single intent is in an unknown state.
func reconciledJournal(t *testing.T) (Journal, Intent) {
	t.Helper()
	j := newJournal(t)
	in, err := NewIntent(token("r"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	if err != nil {
		t.Fatal(err)
	}
	in.State = StateReconcile
	in.LastError = "tool timed out; outcome unknown"
	if err := j.Create(in); err != nil {
		t.Fatal(err)
	}
	return j, in
}

// The exit says the purchase did happen. That resolves the intent as settled
// and unblocks selling, without any second spend.
func TestReconcileSettledResolvesAndUnblocks(t *testing.T) {
	j, in := reconciledJournal(t)
	if ok, _, _ := MaySell(j); ok {
		t.Fatal("unknown outcome did not block selling")
	}
	r := &fakeReconciler{kind: KindSettled}
	res, err := Reconcile(context.Background(), j, in, r, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Intent.State != StateSettled || res.Intent.SettledAt == nil {
		t.Fatalf("settled reconciliation not recorded: %+v", res.Intent)
	}
	if ok, _, _ := MaySell(j); !ok {
		t.Fatal("settled reconciliation did not unblock selling")
	}
}

// The exit says it never saw the token. The intent may be retired, and no
// money moved.
func TestReconcileRefusedRetiresTheIntent(t *testing.T) {
	j, in := reconciledJournal(t)
	r := &fakeReconciler{kind: KindRefused}
	res, err := Reconcile(context.Background(), j, in, r, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Intent.State != StateRefused {
		t.Fatalf("state = %q", res.Intent.State)
	}
	if ok, _, _ := MaySell(j); !ok {
		t.Fatal("retired intent still blocks selling")
	}
}

// The exit still does not know. The intent must stay unresolved: guessing is
// exactly what this package exists to prevent.
func TestReconcileAmbiguousKeepsBlocking(t *testing.T) {
	j, in := reconciledJournal(t)
	for _, kind := range []Kind{KindAmbiguous, KindWaiting} {
		r := &fakeReconciler{kind: kind}
		res, err := Reconcile(context.Background(), j, in, r, fixedNow)
		if err != nil {
			t.Fatal(err)
		}
		if res.Intent.State != StateReconcile {
			t.Fatalf("%q resolved the intent as %q", kind, res.Intent.State)
		}
		// Re-persist is part of the contract, but the original record must
		// still block.
		if ok, _, _ := MaySell(j); ok {
			t.Fatalf("%q unblocked selling", kind)
		}
	}
}

// A reconciler that cannot answer must not change the record.
func TestReconcileErrorLeavesRecordAlone(t *testing.T) {
	j, in := reconciledJournal(t)
	r := &fakeReconciler{err: errors.New("exit unreachable")}
	res, err := Reconcile(context.Background(), j, in, r, fixedNow)
	if err == nil {
		t.Fatal("unreachable reconciler reported success")
	}
	if res.Intent.State != StateReconcile {
		t.Fatalf("state changed on error: %q", res.Intent.State)
	}
	stored, loadErr := j.Load(in.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if stored.State != StateReconcile {
		t.Fatalf("stored record changed on error: %q", stored.State)
	}
	if ok, _, _ := MaySell(j); ok {
		t.Fatal("errored reconciliation unblocked selling")
	}
}

// Already-settled records must not be reconciled into something weaker.
func TestReconcileLeavesSettledRecordsAlone(t *testing.T) {
	j := newJournal(t)
	in, _ := NewIntent(token("s"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	in.State = StateSettled
	at := t0
	in.SettledAt = &at
	if err := j.Create(in); err != nil {
		t.Fatal(err)
	}
	r := &fakeReconciler{kind: KindRefused}
	res, err := Reconcile(context.Background(), j, in, r, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Intent.State != StateSettled {
		t.Fatalf("settled record downgraded to %q", res.Intent.State)
	}
	if r.calls != 0 {
		t.Fatal("settled record was sent for reconciliation")
	}
}

// No reconciler configured is not permission to sell: the intent stays
// unresolved.
func TestReconcileWithoutReconcilerKeepsBlocking(t *testing.T) {
	j, in := reconciledJournal(t)
	res, err := Reconcile(context.Background(), j, in, nil, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Intent.State != StateReconcile {
		t.Fatalf("state = %q", res.Intent.State)
	}
	if ok, _, _ := MaySell(j); ok {
		t.Fatal("missing reconciler unblocked selling")
	}
}

// Reconciliation runs from the journal, not from a record the caller holds:
// a restart must be able to sweep every unresolved intent.
func TestReconcilePendingSweepsJournal(t *testing.T) {
	j := newJournal(t)
	for _, s := range []string{"a", "b"} {
		in, _ := NewIntent(token(s), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
		in.State = StateReconcile
		if err := j.Create(in); err != nil {
			t.Fatal(err)
		}
	}
	r := &fakeReconciler{kind: KindSettled}
	n, err := ReconcilePending(context.Background(), j, r, fixedNow, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || r.calls != 2 {
		t.Fatalf("swept %d, reconciled %d", n, r.calls)
	}
	if ok, _, _ := MaySell(j); !ok {
		t.Fatal("sweep did not unblock selling")
	}
}
