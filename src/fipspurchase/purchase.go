package fipspurchase

import (
	"context"
	"errors"
	"fmt"
)

// Purchase is the one entry point a caller should use. Its ordering is the
// safety property, and it is enforced here rather than documented for callers to
// remember:
//
//  1. persist the intent (fsync, atomic rename)
//  2. invoke the tool once
//  3. classify; an undecided or unknown result returns ActionReconcile and the
//     caller MUST call Recover with the same token identity, never a new one
//
// There is no path from this function to a second invocation.
type Purchase struct {
	Store  IntentStore
	Runner Runner
	// Args builds the tool arguments for an intent. Injectable so a different
	// buyer binary can be swapped in without touching this file.
	Args func(Intent) []string
}

// Execute records the intent and performs exactly one invocation.
//
// If Put fails, nothing is invoked: an invocation we cannot account for is the
// one case that can genuinely lose money.
func (p Purchase) Execute(ctx context.Context, intent Intent) (Result, error) {
	if p.Store == nil {
		return Result{}, fmt.Errorf("fipspurchase: no intent store")
	}
	if p.Runner == nil {
		return Result{}, fmt.Errorf("fipspurchase: no runner")
	}
	if err := intent.Validate(); err != nil {
		return Result{}, err
	}
	if err := p.Store.Put(ctx, intent); err != nil {
		return Result{}, fmt.Errorf("fipspurchase: refusing to invoke without a durable intent: %w", err)
	}
	args := []string{"buy", intent.ExitNpub, intent.Package, "--token-file", "-", "--json"}
	if p.Args != nil {
		args = p.Args(intent)
	}
	code, stdout, stderr, err := p.Runner.Buy(ctx, args)
	if err != nil {
		// The process never started, so nothing was sent and no reconciliation
		// is needed. The intent stays open only if the caller could not observe
		// this; it is reported explicitly, not assumed.
		return Result{Outcome: OutcomeUsage, Said: err.Error()}, fmt.Errorf("fipspurchase: tool did not start: %w", err)
	}
	res, parseErr := ClassifyOutput(code, stdout, stderr)
	if parseErr != nil {
		// Exit 0 with unreadable output: the purchase may well have happened.
		// Keep the intent open; the caller must reconcile.
		return res, nil
	}
	switch Next(res.Outcome) {
	case ActionComplete:
		if err := p.Store.Close(ctx, intent.TokenID, ActionComplete); err != nil {
			return res, fmt.Errorf("fipspurchase: purchase done but intent not closed: %w", err)
		}
	case ActionAbort:
		if err := p.Store.Close(ctx, intent.TokenID, ActionAbort); err != nil {
			return res, fmt.Errorf("fipspurchase: refusal not recorded: %w", err)
		}
	}
	return res, nil
}

// Recover asks again about an intent that is still open. It refuses a token whose
// intent was never recorded, and it closes the intent on a terminal answer.
//
// This is the only sanctioned response to an undecided purchase. It sends the
// same token, which the tool treats as the same purchase; the tool reports
// `again: true` when that token had already bought the package, which is how a
// lost answer is recognised rather than paid twice.
func (p Purchase) Recover(ctx context.Context, tokenID string) (Result, error) {
	if p.Store == nil || p.Runner == nil {
		return Result{}, fmt.Errorf("fipspurchase: recovery needs a store and a runner")
	}
	intent, err := p.Store.Get(ctx, tokenID)
	if errors.Is(err, ErrNoIntent) {
		return Result{}, fmt.Errorf("%w: token %q", ErrNoIntent, tokenID)
	}
	if err != nil {
		return Result{}, err
	}
	args := []string{"buy", intent.ExitNpub, intent.Package, "--token-file", "-", "--json"}
	if p.Args != nil {
		args = p.Args(intent)
	}
	code, stdout, stderr, err := p.Runner.Buy(ctx, args)
	if err != nil {
		return Result{Outcome: OutcomeUnknown, Said: err.Error()}, fmt.Errorf("fipspurchase: tool did not start: %w", err)
	}
	res, parseErr := ClassifyOutput(code, stdout, stderr)
	if parseErr != nil {
		return res, nil
	}
	switch Next(res.Outcome) {
	case ActionComplete:
		if err := p.Store.Close(ctx, tokenID, ActionComplete); err != nil {
			return res, fmt.Errorf("fipspurchase: recovered but intent not closed: %w", err)
		}
	case ActionAbort:
		if err := p.Store.Close(ctx, tokenID, ActionAbort); err != nil {
			return res, fmt.Errorf("fipspurchase: refusal not recorded: %w", err)
		}
	}
	return res, nil
}
