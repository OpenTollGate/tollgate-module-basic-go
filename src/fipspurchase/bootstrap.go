package fipspurchase

// First-token bootstrap: the zero-float case.
//
// A router with no uplink of its own and an empty wallet has exactly one asset —
// the customer's first token. The rules below are what makes that asset safe to
// forward, and each exists because the obvious implementation loses money:
//
//  1. Forward the token WHOLE and UNSPENT. No split, no swap, no first-transaction
//     margin. Any of those converts one proof into several, and a partial
//     conversion that fails halfway strands the customer's value at a mint the
//     router cannot reach (#375/#480 in the wallet's history).
//  2. Check compatibility BEFORE forwarding: the exit must take cashu, must sell
//     the package, and must accept a mint the token belongs to. A good token sent
//     to an exit that cannot use it is a stranded token.
//  3. Grant access only after the exit reports settlement. "The exit answered" is
//     not settlement.
//  4. Credit the customer exactly once. The router must never also redeem the same
//     proof locally, and a replay of the same bootstrap must not credit twice.
//
// The bootstrap deliberately does not require a funded wallet: requiring one would
// mean the zero-float case does not exist.

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// ErrAlreadyBootstrapped is returned when a bootstrap replays a token that has
// already produced a credit. It is not a failure: it is the replay guard working.
var ErrAlreadyBootstrapped = errors.New("fipspurchase: this token already bootstrapped")

// ErrIncompatibleOffer is returned when the offer cannot settle, so forwarding
// would strand the token.
var ErrIncompatibleOffer = errors.New("fipspurchase: offer cannot settle this token")

// ErrNotSettled is returned when the exit has not reported settlement. Access must
// not be granted.
var ErrNotSettled = errors.New("fipspurchase: settlement not established")

// BootstrapRequest is one attempt to turn a customer's first token into access.
type BootstrapRequest struct {
	// Terms is the exit's own terms answer, as `terms --json` printed it.
	Terms string
	// ExitNpub is the exit the operator selected.
	ExitNpub string
	// Package is the package to buy.
	Package string
	// TokenMint is the mint the customer's token belongs to.
	TokenMint string
	// RouterMints are the mints this router accepts.
	RouterMints []string
	// TokenYs are the proofs of the customer's token hashed to curve points. They are
	// DERIVED from TokenSecrets inside Run, so they cannot be supplied from elsewhere:
	// asking the mint about Y values that did not come from the token being reconciled
	// would be a true answer to the wrong question.
	//
	// Empty only when the caller passes TokenSecrets instead; see TokenSecrets.
	TokenYs []string
	// TokenSecrets are the customer's proof secrets, in order. Run derives TokenYs from
	// them and refuses to reconcile when it cannot, so a purchase is never settled
	// against proofs that belong to some other token.
	TokenSecrets []string
	// Intent is the durable record written before the exit is asked for anything.
	Intent Intent
}

// Credit is what the customer gets, once.
type Credit struct {
	Customer string
	Bytes    int64
	Package  string
}

// CreditLedger records that a customer was credited. It must be idempotent per
// token identity: a second write for the same token is an error, not a second
// credit.
type CreditLedger interface {
	// CreditOnce grants the credit, or returns ErrAlreadyBootstrapped when this
	// token already produced one.
	CreditOnce(ctx context.Context, tokenID string, credit Credit) error
	// Credited reports what this token produced, if anything.
	Credited(ctx context.Context, tokenID string) (Credit, bool, error)
}

// SettlementSource reports whether the exit actually settled a token. This is the
// authority check: a status line is not settlement.
//
// Its argument is the whole request, not the Intent: settlement needs the token's mint
// and the proof values derived from that token, and an Intent deliberately stores
// neither (it carries a token IDENTITY, never token material). Passing the request
// keeps that invariant.
type SettlementSource interface {
	Settled(ctx context.Context, exitNpub string, req BootstrapRequest, result Result) (bool, error)
}

// Bootstrapper performs the zero-float bootstrap. Every collaborator is an
// interface so a shared spec can replace it without touching these rules.
type Bootstrapper struct {
	Store      IntentStore
	Purchase   Purchase
	Settlement SettlementSource
	Ledger     CreditLedger
}

// Run performs one bootstrap attempt. It returns the credit only after the exit
// settled the token and the ledger recorded exactly one credit.
//
// Ordering is the safety property and is enforced here:
//
//	replay check -> offer compatibility -> durable intent -> one invocation
//	-> settlement -> exactly one credit
//
// A failure at any step leaves the intent open for reconciliation, except a
// replay, which never invokes anything.
func (b Bootstrapper) Run(ctx context.Context, req BootstrapRequest, credit Credit) (Credit, error) {
	if b.Store == nil || b.Settlement == nil || b.Ledger == nil {
		return Credit{}, fmt.Errorf("fipspurchase: bootstrap needs a store, a settlement source and a ledger")
	}
	if err := req.Intent.Validate(); err != nil {
		return Credit{}, err
	}
	// 1. Replay: a token that already produced a credit must not produce another,
	//    and must not be sent again.
	if _, done, err := b.Ledger.Credited(ctx, req.Intent.TokenID); err != nil {
		return Credit{}, err
	} else if done {
		return Credit{}, fmt.Errorf("%w: %s", ErrAlreadyBootstrapped, req.Intent.TokenID)
	}
	// 2. Compatibility before forwarding. The token is the customer's only asset;
	//    sending it to an exit that cannot use it strands it.
	if err := Preflight(req.Terms, req.ExitNpub, req.Package, req.RouterMints); err != nil {
		return Credit{}, fmt.Errorf("%w: %v", ErrIncompatibleOffer, err)
	}
	if !tokenMintAccepted(req.Terms, req.TokenMint) {
		return Credit{}, fmt.Errorf("%w: the exit accepts no token of mint %s", ErrIncompatibleOffer, req.TokenMint)
	}
	// 3. One invocation, after the intent is durable. No split, no swap, no margin:
	//    the tool receives the customer's token unchanged, which is what
	//    "--token-file -" with the whole token means.
	res, err := b.Purchase.Execute(ctx, req.Intent)
	if err != nil {
		// Covers "no durable intent, so nothing was sent". Nothing is credited.
		return Credit{}, err
	}
	if res.Outcome != OutcomeDone {
		// Undecided or refused: no credit. The intent stays open for reconciliation.
		return Credit{}, fmt.Errorf("%w: %s", ErrNotSettled, res.Said)
	}
	// 4. Settlement before access. The exit answering 200 is not settlement.
	//
	// The Y values are derived HERE, from this request's own secrets. A caller cannot
	// hand in a set of Y values that came from a different token: the derivation is the
	// binding between "the money moved" and "the token we are reconciling".
	if len(req.TokenYs) == 0 {
		if len(req.TokenSecrets) == 0 {
			return Credit{}, fmt.Errorf("%w: no proof secrets to establish settlement with", ErrNotSettled)
		}
		ys, err := YsForProofSecrets(req.TokenSecrets)
		if err != nil {
			return Credit{}, fmt.Errorf("%w: %v", ErrNotSettled, err)
		}
		req.TokenYs = ys
	}
	settled, err := b.Settlement.Settled(ctx, req.ExitNpub, req, res)
	if err != nil {
		return Credit{}, fmt.Errorf("fipspurchase: settlement check failed: %w", err)
	}
	if !settled {
		return Credit{}, ErrNotSettled
	}
	// 5. Exactly one downstream credit.
	if err := b.Ledger.CreditOnce(ctx, req.Intent.TokenID, credit); err != nil {
		return Credit{}, err
	}
	return credit, nil
}

// tokenMintAccepted reports whether the exit's terms name the token's mint. Without
// this, an exit that accepts *some* mint passes Preflight and still refuses the
// token.
func tokenMintAccepted(rawTerms, tokenMint string) bool {
	t, err := ParseTerms(rawTerms)
	if err != nil {
		return false
	}
	if tokenMint == "" {
		return false
	}
	for _, m := range t.Mints {
		if canonicalMint(m) != "" && canonicalMint(m) == canonicalMint(tokenMint) {
			return true
		}
	}
	return false
}

// MemoryLedger is an in-memory CreditLedger: correct semantics, no durability. It
// exists for tests and for a first integration, and it says so.
type MemoryLedger struct {
	mu      sync.Mutex
	credits map[string]Credit
}

// NewMemoryLedger returns an empty ledger.
func NewMemoryLedger() *MemoryLedger {
	return &MemoryLedger{credits: map[string]Credit{}}
}

// CreditOnce implements CreditLedger.
func (l *MemoryLedger) CreditOnce(_ context.Context, tokenID string, credit Credit) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.credits[tokenID]; ok {
		return fmt.Errorf("%w: %s", ErrAlreadyBootstrapped, tokenID)
	}
	l.credits[tokenID] = credit
	return nil
}

// Credited implements CreditLedger.
func (l *MemoryLedger) Credited(_ context.Context, tokenID string) (Credit, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.credits[tokenID]
	return c, ok, nil
}
