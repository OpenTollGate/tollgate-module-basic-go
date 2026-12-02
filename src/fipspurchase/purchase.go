package fipspurchase

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
)

// Purchase is the one entry point a caller should use. Its ordering is the
// safety property, and it is enforced here rather than documented for callers to
// remember:
//
//  1. persist the byte-bound intent (fsync, exclusive publication)
//  2. invoke the tool once
//  3. classify; an undecided or unknown result returns ActionReconcile and the
//     caller MUST call Recover with the same token identity, never a new one
//
// There is no path from this function to a second invocation.
type Purchase struct {
	Store  IntentStore
	Runner Runner
	// TokenSource resolves the exact whole token for this durable intent. It must
	// use trusted custody storage, returning the same bytes on recovery. It must
	// not log tokens. The journal's legacy TokenID is not a token commitment.
	TokenSource func(context.Context, Intent) (string, error)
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
	token, err := p.token(ctx, intent)
	if err != nil {
		return Result{Outcome: OutcomeUnknown}, err
	}
	store, release, err := ownIntent(ctx, p.Store, intent.TokenID)
	if err != nil {
		return Result{Outcome: OutcomeUnknown}, err
	}
	defer release()
	p.Store = store
	intent.TokenSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
	if err := p.Store.Put(ctx, intent); err != nil {
		return Result{Outcome: OutcomeUnknown}, fmt.Errorf("fipspurchase: refusing to invoke without a durable intent: %w", err)
	}
	args := []string{"buy", intent.ExitNpub, intent.Package, "--token-file", "-", "--json"}
	if p.Args != nil {
		args = p.Args(intent)
	}
	code, stdout, stderr, err := p.Runner.Buy(ctx, args, token)
	if err != nil {
		// An arbitrary runner error cannot prove that nothing was sent.
		// Do not surface runner diagnostics: they may contain bearer material.
		return Result{Outcome: OutcomeUnknown}, errors.New("fipspurchase: invocation uncertain; reconcile the recorded intent")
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

// token resolves custody input before invoking; source errors are deliberately
// opaque because a source may include the bearer token in its diagnostics.
func (p Purchase) token(ctx context.Context, intent Intent) (string, error) {
	if p.TokenSource == nil {
		return "", errors.New("fipspurchase: no token source")
	}
	token, err := p.TokenSource(ctx, intent)
	if err != nil || strings.TrimSpace(token) == "" {
		return "", errors.New("fipspurchase: token unavailable")
	}
	return token, nil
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
	store, release, err := ownIntent(ctx, p.Store, tokenID)
	if err != nil {
		return Result{Outcome: OutcomeUnknown}, err
	}
	defer release()
	p.Store = store
	intent, err := p.Store.Get(ctx, tokenID)
	if errors.Is(err, ErrNoIntent) {
		return Result{}, fmt.Errorf("%w: token %q", ErrNoIntent, tokenID)
	}
	if err != nil {
		return Result{}, err
	}
	if intent.TokenSHA256 == "" {
		return Result{Outcome: OutcomeUnknown}, errors.New("fipspurchase: legacy intent has no byte commitment; operator reconciliation required")
	}
	token, err := p.token(ctx, intent)
	if err != nil {
		return Result{Outcome: OutcomeUnknown}, err
	}
	if intent.TokenSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(token))) {
		return Result{Outcome: OutcomeUnknown}, errors.New("fipspurchase: token byte commitment mismatch; operator reconciliation required")
	}
	args := []string{"buy", intent.ExitNpub, intent.Package, "--token-file", "-", "--json"}
	if p.Args != nil {
		args = p.Args(intent)
	}
	code, stdout, stderr, err := p.Runner.Buy(ctx, args, token)
	if err != nil {
		return Result{Outcome: OutcomeUnknown}, errors.New("fipspurchase: recovery uncertain; reconcile the recorded intent")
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
