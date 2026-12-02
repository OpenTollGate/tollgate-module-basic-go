// Package fipspurchase defines the seam a buyer uses to purchase access from a
// fips exit, and the recovery rules for an invocation whose outcome is unknown.
//
// The rules come from the shipped CLI's own documented contract
// (fr34aky/fips-exit, docs/buying-from-linux.md), not from guesses:
//
//   - exit 0: done
//   - exit 1: the exit refused, or the command failed
//   - exit 3: NOT DECIDED -- an order still waits, or a token's end is unknown
//   - exit 2: the command was asked wrongly
//
// The command keeps its own state under ~/.local/state/fips-exit-pay/<npub>.json
// and re-sends the same token as the same purchase, so an undecided invocation
// is recoverable by asking again. That is the whole safety property this package
// encodes: an undecided outcome is reconciled, never treated as a failure and
// never followed by a second spend.
package fipspurchase

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Outcome is what one invocation of the buy tool told us.
type Outcome string

const (
	// OutcomeDone means the purchase completed.
	OutcomeDone Outcome = "done"
	// OutcomeRefused means the exit refused, or the tool failed for a reason it
	// reported. No money moved that we did not intend.
	OutcomeRefused Outcome = "refused"
	// OutcomeUndecided means the tool does not know. An order may be waiting, or
	// a token may have been accepted with the answer lost. This is NOT failure.
	OutcomeUndecided Outcome = "undecided"
	// OutcomeUsage means the invocation was malformed. Nothing was attempted.
	OutcomeUsage Outcome = "usage"
	// OutcomeUnknown is the zero value and any code we do not recognise. It is
	// treated as undecided: an unrecognised result is not evidence of failure.
	OutcomeUnknown Outcome = "unknown"
)

// ErrNoIntent is returned when recovery is asked about a purchase that was never
// recorded. Refusing here is deliberate: without durable intent there is nothing
// to reconcile against, so the only safe action is to stop and say so.
var ErrNoIntent = errors.New("fipspurchase: no recorded purchase intent")

// ErrRecoveryRequired forbids creating a fresh purchase over existing state.
var ErrRecoveryRequired = errors.New("fipspurchase: recovery required; intent already exists")

// ErrIntentClosed forbids replay of a terminal purchase.
var ErrIntentClosed = errors.New("fipspurchase: intent is closed")

// Classify maps the tool's documented exit code to an Outcome.
func Classify(exitCode int) Outcome {
	switch exitCode {
	case 0:
		return OutcomeDone
	case 1:
		return OutcomeRefused
	case 2:
		return OutcomeUsage
	case 3:
		return OutcomeUndecided
	default:
		// Includes a killed process, a signal, and any code the contract does not
		// define. We cannot distinguish "never ran" from "ran and lost the
		// answer", so it is undecided.
		return OutcomeUnknown
	}
}

// Action is what the caller must do next. There is deliberately no "spend again"
// action: a second spend is only ever reachable through a fresh intent the
// operator created knowingly, never as an automatic retry after ambiguity.
type Action string

const (
	// ActionComplete means the purchase is finished; nothing to reconcile.
	ActionComplete Action = "complete"
	// ActionReconcile means ask the tool again about the same intent. The tool
	// re-sends the same token as the same purchase, so this cannot double-spend.
	ActionReconcile Action = "reconcile"
	// ActionAbort means nothing was attempted or the exit refused; the intent is
	// closed and no further spend follows from it.
	ActionAbort Action = "abort"
)

// Intent is the durable record that must exist BEFORE the tool is invoked. It
// carries the token's identity so that a later invocation can be recognised as
// the same purchase rather than a new one.
type Intent struct {
	// ExitNpub identifies the exit the purchase is for.
	ExitNpub string
	// Package is the package identifier the buyer asked for.
	Package string
	// TokenID is a stable identity for the token, derived by the caller before
	// the first invocation. It must not be the token itself: the state file is
	// long-lived and a token is a bearer instrument.
	TokenID string
	// TokenSHA256 commits to exact stdin bytes, not Cashu semantic identity.
	// Empty denotes a legacy record, which cannot be automatically replayed.
	TokenSHA256 string `json:"token_sha256,omitempty"`
	// MintURL is recorded so a mismatch is visible during reconciliation.
	MintURL string
	// CreatedAt is the operator's clock when the intent was recorded.
	CreatedAt time.Time
}

// Validate rejects an intent that could not be reconciled later.
func (i Intent) Validate() error {
	if i.ExitNpub == "" || i.Package == "" || i.TokenID == "" {
		return fmt.Errorf("fipspurchase: intent needs exit npub, package and token identity")
	}
	if i.CreatedAt.IsZero() {
		return fmt.Errorf("fipspurchase: intent needs a creation time")
	}
	return nil
}

// IntentStore persists intents. The file-backed implementation is the only one
// that matters in production; an in-memory one exists for tests.
type IntentStore interface {
	// Put records the intent durably. It must return only after the record is on
	// stable storage: the whole point is that it survives the crash that follows.
	// Put MUST atomically reject every existing TokenID, including identical or
	// closed records. Only Recover may invoke an existing open intent.
	Put(ctx context.Context, intent Intent) error
	// Get returns an open recorded intent, ErrNoIntent, or ErrIntentClosed.
	// It MUST reject terminal records to prevent automatic replay.
	Get(ctx context.Context, tokenID string) (Intent, error)
	// Close marks the intent finished or abandoned.
	Close(ctx context.Context, tokenID string, action Action) error
}

// Next decides what follows one invocation.
//
// only the outcomes that carry evidence of progress are allowed to move forward;
// every ambiguous or unrecognised result reconciles.
func Next(outcome Outcome) Action {
	switch outcome {
	case OutcomeDone:
		return ActionComplete
	case OutcomeRefused, OutcomeUsage:
		return ActionAbort
	default:
		return ActionReconcile
	}
}

// Reconcile is the recovery entry point: it refuses to plan anything for an
// intent that was never recorded, then returns the action for the observed
// outcome.
func Reconcile(ctx context.Context, store IntentStore, tokenID string, outcome Outcome) (Action, Intent, error) {
	if store == nil {
		return "", Intent{}, fmt.Errorf("fipspurchase: no intent store")
	}
	intent, err := store.Get(ctx, tokenID)
	if errors.Is(err, ErrNoIntent) {
		// Nothing was recorded before the invocation, so we cannot tell whether
		// this token was already sent. Reconciling would be guesswork and
		// spending again would be unsafe.
		return "", Intent{}, fmt.Errorf("%w: token %q", ErrNoIntent, tokenID)
	}
	if err != nil {
		return "", Intent{}, err
	}
	action := Next(outcome)
	if action == ActionComplete || action == ActionAbort {
		if err := store.Close(ctx, tokenID, action); err != nil {
			return "", intent, fmt.Errorf("fipspurchase: close intent: %w", err)
		}
	}
	return action, intent, nil
}
