package purchase

import (
	"context"
	"fmt"
	"time"
)

// Reconciler answers, for one intent, what the exit says became of the token.
//
// It is an interface because the question has more than one possible answer
// source: the exit's own order endpoint, a mint's NUT-07 checkstate, or an
// operator. None of them is part of this package.
type Reconciler interface {
	// Reconcile reports the outcome for one intent. An error means the
	// question could not be answered; it must never be read as "not spent".
	Reconcile(ctx context.Context, in Intent) (Outcome, error)
}

// Reconcile asks what became of one intent and records the answer.
//
// The rules:
//   - settled records are never reconciled; there is nothing to learn and a
//     downgrade would lose a real purchase.
//   - a settled answer resolves the intent and unblocks selling.
//   - an authoritative refusal retires the intent.
//   - anything else — waiting, ambiguous, or a reconciler that failed — leaves
//     the intent unresolved, and selling stays blocked.
//
// No branch here ever re-sends the token. Reconciliation is a question, not a
// second purchase.
func Reconcile(ctx context.Context, j Journal, in Intent, r Reconciler, now func() time.Time) (Result, error) {
	if now == nil {
		now = time.Now
	}
	res := Result{Intent: in}
	if in.State == StateSettled {
		// Nothing to learn, and nothing may weaken it.
		res.Outcome = Outcome{Kind: KindAlreadyBought, Detail: "record already settled"}
		return res, nil
	}
	if r == nil {
		// No way to ask is not an answer. Leave the record alone.
		res.Outcome = Outcome{Kind: KindAmbiguous, Detail: "no reconciler configured"}
		return res, nil
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	out, err := r.Reconcile(ctx, in)
	// An adapter must honour cancellation; do not accept a late result even
	// if it returns success after its context was cancelled.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, ctxErr
	}
	if err != nil {
		// The question failed. The record is unchanged, and selling stays
		// blocked, which is the whole point of having a record.
		res.Outcome = Outcome{Kind: KindAmbiguous, Detail: redact(err.Error())}
		return res, fmt.Errorf("purchase: reconcile %s: %w", in.ID, err)
	}
	switch out.Kind {
	case KindSettled, KindAlreadyBought:
		in.State = StateSettled
		t := now().UTC()
		in.SettledAt = &t
		in.LastError = ""
	case KindRefused:
		// The exit is certain it never saw the token, so nothing was spent.
		in.State = StateRefused
		in.LastError = redact(out.Detail)
	default:
		// Waiting or ambiguous: still unknown. Keep the record unresolved and
		// update only what the exit said, so an operator can see progress.
		in.State = StateReconcile
		in.LastError = redact(out.Detail)
	}
	res.Outcome = out
	res.Intent = in
	if err := j.Update(in); err != nil {
		return res, fmt.Errorf("purchase: persist reconciliation: %w", err)
	}
	return res, nil
}

// ReconcilePending sweeps every unresolved intent in the journal.
//
// This is what a router runs at startup and on a timer. It deliberately keeps
// going after a failed record: one unreachable exit must not stop the others
// from being resolved, and every record it cannot resolve stays blocking.
//
// It returns how many intents it settled or retired, not how many it visited,
// so a caller that logs the number is not misled into thinking the queue is
// clear when it is not.
func ReconcilePending(ctx context.Context, j Journal, r Reconciler, now func() time.Time, timeout time.Duration) (int, error) {
	pending, err := j.Pending()
	if err != nil {
		return 0, err
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	resolved := 0
	var firstErr error
	for _, in := range pending {
		if err := ctx.Err(); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			break
		}
		one := ctx
		cancel := func() {}
		if timeout > 0 {
			one, cancel = context.WithTimeout(ctx, timeout)
		}
		res, rerr := Reconcile(one, j, in, r, now)
		cancel()
		if rerr != nil {
			if firstErr == nil {
				firstErr = rerr
			}
			continue
		}
		if res.Intent.State == StateSettled || res.Intent.State == StateRefused {
			resolved++
		}
	}
	return resolved, firstErr
}
