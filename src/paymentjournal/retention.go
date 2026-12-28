package paymentjournal

import (
	"errors"
	"sort"
	"time"
)

// Retention is the policy for reclaiming journal capacity.
//
// # WHY THIS EXISTS
//
// maxRecords is a hard cap that counts every operation whatever its state, and the store has
// no delete path. A caller that journals one record per unit of business therefore stops being
// able to record anything once it has done maxRecords units of business — permanently, and
// without an adversary. Measured on the LNURLcash redemption rail: sale 1024 was refused, and
// every sale after it too.
//
// That is not a bug in the caller. A journal whose capacity is consumed by COMPLETED work has
// no bound on lifetime, only on lifetime *volume*, and the two are different promises. The
// bound that makes bytes-at-rest and fsync cost finite is worth keeping; counting finished
// records against it is not.
//
// # WHAT MAY BE RECLAIMED
//
// Only records that are durably finished: Completed and Failed. Anything that can still
// advance — Prepared, Submitted, Unknown, Awaiting, PaidFeePending, Paid, GrantPending — is
// untouchable, because those states are exactly what reconciliation and duplicate-suppression
// read. Dropping one would re-open a money move for a second attempt, which is the failure
// this store exists to prevent.
//
// Paid is in that untouchable set, not in the finished one. An incoming Paid still owes the
// grant (Paid -> GrantPending -> Completed) and an outgoing Paid still owes its completion
// (Paid -> Completed), so a Paid record is an unfinished obligation, not a settled one.
// Reclaiming it would erase the only local proof that a grant is still owed.
//
// # WHAT RECLAIMING COSTS
//
// A reclaimed record can no longer answer "have I seen this before?". That question has two
// different answers depending on the state:
//
//   - Failed: the move definitively did not happen, so forgetting it is safe. A retry is a
//     legitimate new attempt.
//   - Completed: the move DID happen. Forgetting it means nothing local remembers it.
//     Whether that is safe depends entirely on whether the thing on the other side can be
//     asked — a mint that still reports the quote, an issuer that refuses a spent note. When
//     it cannot, the record must be kept, which is why the default keeps settled records.
//
// So the default is deliberately the conservative one, and a caller that knows its settled
// records are safe to forget opts in by setting PruneSettled. Silence gets the safe behaviour.
// Reclaiming Completed also drops this store's only invoice/operation-uniqueness history, so a
// caller that opts in must supply its own durable deduplication (incoming grant idempotency,
// outgoing budget history) — remote settlement lookup alone does not replace it.
//
// The field is named for the DANGEROUS choice on purpose. An earlier revision called it
// KeepSettled, which made the zero value the aggressive one while the prose above promised the
// opposite — a caller writing the obvious `Retention{KeepFor: time.Hour}` silently deleted
// settled sales. A bool whose zero value is safe cannot be misread; a bool whose zero value
// destroys money can.
type Retention struct {
	// KeepFor is how long a terminal record is kept after its last update. Zero disables all
	// pruning, which is the current behaviour and stays the default.
	KeepFor time.Duration

	// PruneSettled, when true, also reclaims Completed records once they are older than
	// KeepFor, leaving only Failed ones. Setting it asserts that forgetting a settled
	// record is safe because the other side can still be asked — a mint that still reports
	// the quote, an issuer that refuses a spent note — AND that the caller keeps its own
	// durable deduplication, because reclaiming Completed also drops this store's only
	// invoice/operation-uniqueness history. Paid is never reclaimed: it is an unfinished
	// obligation (a grant or a completion still owed), not a settled record.
	//
	// Leave it false for a caller whose settled records are the ONLY local evidence that a
	// payment happened. The LNURLcash rail is exactly that caller: the issuer's own
	// confirmation was the settlement signal and the note is not otherwise recorded, so it must
	// not set this.
	PruneSettled bool

	// MaxRecords is how many records the store will admit. Zero means maxRecords, the format
	// ceiling. A caller may lower it, and that lower bound is enforced where records are
	// admitted — Prepare refuses at it and Capacity reports it. Raising it past maxRecords is
	// refused with ErrRetentionPolicy rather than clamped, because a silent clamp would make the
	// configured bound a lie.
	//
	// The bound gates admission only. Re-opening or reconfiguring a journal under a smaller cap
	// never removes or hides records already on disk: those are money that already moved, so
	// admission simply stops until pruning brings the journal back under the new bound.
	MaxRecords int
}

// capFor returns the number of records the store will allow, given this policy.
func (r Retention) capFor() int {
	if r.MaxRecords <= 0 || r.MaxRecords > maxRecords {
		return maxRecords
	}
	return r.MaxRecords
}

// validate refuses a policy the store cannot honour rather than clamping it. A clamped cap
// would make the caller's configured bound a lie: an operator who lowers MaxRecords believes
// admission stops there, and one who raises it believes it moved.
func (r Retention) validate() error {
	if r.MaxRecords < 0 {
		return ErrRetentionPolicy
	}
	if r.MaxRecords > maxRecords {
		return ErrRetentionPolicy
	}
	return nil
}

// ErrRetentionPolicy reports a retention policy that is out of range or contradictory.
var ErrRetentionPolicy = errors.New("payment journal: retention policy out of range")

// reclaimable reports whether a record in this state may be dropped.
//
// terminal() is part of the predicate rather than a separate guard checked later: a state that
// can still advance is never reclaimable by construction, so no future edit here can make Prune
// drop an in-flight record. Failed is always reclaimable because the move definitively did not
// happen, so a retry is a new attempt rather than a duplicate. Completed is reclaimed only when
// the caller has explicitly said forgetting it is safe (PruneSettled) — silence keeps money.
// Paid is never reclaimable: it is not terminal, so it never reaches the second line.
func (r Retention) reclaimable(op Operation) bool {
	if !terminal(op.State) {
		return false
	}
	return op.State == Failed || r.PruneSettled
}

// Prune reclaims finished records according to the policy and reports how many went.
//
// It is atomic with respect to Prepare and Advance: it takes the same write lock, decides on a
// copy, and persists in one rename. A crash mid-prune leaves either the old set or the new one,
// never a partial journal — the same guarantee every other mutation here has.
//
// Records that cannot be reclaimed — anything still in flight, or settled under a policy that
// keeps settled records — are skipped, never fatal. A live journal has in-flight operations at
// essentially all times, so a prune that aborted on one would never run at all, and the cap this
// exists to bound would silently revert to a lifetime limit.
func (s *Store) Prune(ret Retention, now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return 0, err
	}
	if ret.KeepFor <= 0 {
		return 0, nil
	}
	cutoff := now.Add(-ret.KeepFor)

	next := s.copyData()
	dropped := 0
	for id, op := range next.Operations {
		if !op.UpdatedAt.Before(cutoff) {
			continue // not old enough
		}
		// reclaimable() carries the terminal() test, so an in-flight record can never reach
		// the delete below. Age is not progress: such a record is kept forever.
		if !ret.reclaimable(op) {
			continue
		}
		delete(next.Operations, id)
		dropped++
	}
	if dropped == 0 {
		return 0, nil
	}
	if err := s.persist(next, false); err != nil {
		return 0, err
	}
	return dropped, nil
}

// terminal reports whether a state is durably finished and can never advance again.
//
// Paid is deliberately NOT terminal. An incoming Paid still owes a grant
// (Paid -> GrantPending -> Completed) and an outgoing Paid still owes a completion
// (Paid -> Completed), so a Paid record is an unfinished obligation. Treating it as
// terminal hid it from OldestInFlight and let an opt-in PruneSettled erase it before the
// grant/completion it still owed — the wrong lifecycle assumption this fixes.
func terminal(st State) bool {
	switch st {
	case Completed, Failed:
		return true
	}
	return false
}

// Capacity reports the current record count and the bound actually in force, so an
// operator-facing caller can warn before a refusal instead of discovering it at admission. The
// limit is the policy's cap, not the format ceiling: a lowered bound must be visible here or it
// is invisible right up until prepares start failing. It is deliberately cheaper than List: it
// counts under the lock and copies nothing.
func (s *Store) Capacity() (used, limit int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(); e != nil {
		return 0, 0, e
	}
	return len(s.data.Operations), s.capacityLocked(), nil
}

// OldestInFlight reports the oldest record that is still in flight, so a caller can tell a
// journal that is full of finished work (prunable, benign) from one whose slots are all held by
// operations that never resolved (a real wedge that pruning cannot fix).
func (s *Store) OldestInFlight() (Operation, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return Operation{}, false, err
	}
	var inFlight []Operation
	for _, op := range s.data.Operations {
		if !terminal(op.State) {
			inFlight = append(inFlight, clone(op))
		}
	}
	if len(inFlight) == 0 {
		return Operation{}, false, nil
	}
	sort.Slice(inFlight, func(i, j int) bool { return inFlight[i].CreatedAt.Before(inFlight[j].CreatedAt) })
	return inFlight[0], true, nil
}
