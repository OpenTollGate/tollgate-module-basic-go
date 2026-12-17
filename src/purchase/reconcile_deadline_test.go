package purchase

import (
	"context"
	"errors"
	"testing"
)

type cancellingReconciler struct{ cancel context.CancelFunc }

func (r cancellingReconciler) Reconcile(context.Context, Intent) (Outcome, error) {
	r.cancel()
	return Outcome{Kind: KindSettled, Package: "late-package"}, nil
}

func TestCancelledReconcileDoesNotResolveIntent(t *testing.T) {
	j, in := reconciledJournal(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := Reconcile(ctx, j, in, cancellingReconciler{cancel}, fixedNow)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("late answer accepted: %v", err)
	}
	stored, err := j.Load(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != StateReconcile {
		t.Fatalf("late answer changed state to %s", stored.State)
	}
}

func TestAlreadyCancelledReconcileDoesNotCallAdapter(t *testing.T) {
	j, in := reconciledJournal(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &fakeReconciler{kind: KindSettled}
	_, err := Reconcile(ctx, j, in, r, fixedNow)
	if !errors.Is(err, context.Canceled) || r.calls != 0 {
		t.Fatalf("error=%v adapter calls=%d", err, r.calls)
	}
}
