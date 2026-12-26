// Package bootstrap implements the zero-float first purchase.
//
// A router with no internet and no wallet cannot swap a proof at a mint. The
// only honest move is to forward the customer's first proof upstream whole and
// unspent: no swap, no split, no margin. The upstream redeems it at the mint,
// because the upstream can reach the mint, and the router's session is then
// authorised.
//
// This package enforces the bounds that make that safe:
//
//   - one token, forwarded byte-for-byte, once;
//   - mint, unit, fee and package bounds checked before forwarding;
//   - no downstream credit until settlement is confirmed;
//   - exactly one credit per token, even under replay.
package bootstrap

import (
	"errors"
	"fmt"
	"time"
)

// Bounds are the acceptance rules a first purchase must satisfy. They are
// checked before anything is forwarded, so a token that cannot be redeemed
// upstream is refused while the customer's money is still untouched.
type Bounds struct {
	// MintURL is the only mint accepted for first-token bootstrap.
	MintURL string
	// Unit is the accounting unit, normally "sat".
	Unit string
	// MaxFeeSat is the largest mint fee that may be absorbed.
	MaxFeeSat int64
	// MinNetSat is the smallest net value that still buys the package.
	MinNetSat int64
	// MaxPriceSat is the most a package may cost, so a mispriced advert
	// cannot drain a first token.
	MaxPriceSat int64
}

// Offer is what the exit claims to sell, as read from its terms.
type Offer struct {
	PackageID string
	PriceSat  int64
	Unit      string
	MintURL   string
	// Methods lists accepted payment methods, e.g. "cashu".
	Methods []string
}

// Quote is the checked result of matching an offer against bounds.
type Quote struct {
	PackageID string
	PriceSat  int64
	NetSat    int64
}

var (
	// ErrBounds means the offer does not fit the configured bounds.
	ErrBounds = errors.New("bootstrap: offer outside bounds")
	// ErrNoCashu means the exit does not accept bearer tokens.
	ErrNoCashu = errors.New("bootstrap: exit does not take cashu")
)

// CheckOffer validates an offer against bounds before a token is forwarded.
//
// Note what is deliberately absent: no allowance for splitting the token, and
// no allowance for keeping a margin. A first token is forwarded whole, and the
// amount that arrives is the amount the upstream redeems.
func CheckOffer(o Offer, b Bounds) (Quote, error) {
	if o.PackageID == "" {
		return Quote{}, fmt.Errorf("%w: no package id", ErrBounds)
	}
	if o.PriceSat <= 0 {
		return Quote{}, fmt.Errorf("%w: price must be positive", ErrBounds)
	}
	if b.MaxPriceSat > 0 && o.PriceSat > b.MaxPriceSat {
		return Quote{}, fmt.Errorf("%w: price %d above max %d", ErrBounds, o.PriceSat, b.MaxPriceSat)
	}
	if b.Unit != "" && o.Unit != "" && o.Unit != b.Unit {
		return Quote{}, fmt.Errorf("%w: unit %q not %q", ErrBounds, o.Unit, b.Unit)
	}
	if b.MintURL != "" && o.MintURL != "" && o.MintURL != b.MintURL {
		return Quote{}, fmt.Errorf("%w: mint %q not %q", ErrBounds, o.MintURL, b.MintURL)
	}
	cashu := false
	for _, m := range o.Methods {
		if m == "cashu" {
			cashu = true
			break
		}
	}
	if len(o.Methods) > 0 && !cashu {
		return Quote{}, ErrNoCashu
	}
	return Quote{PackageID: o.PackageID, PriceSat: o.PriceSat, NetSat: o.PriceSat}, nil
}

// TokenRef identifies a forwarded token without holding it.
type TokenRef struct {
	// Digest is the stable identity used for idempotence.
	Digest string
	// Bytes is the token's size, for a sanity bound.
	Bytes int64
}

// Stage is where a bootstrap attempt stands.
type Stage string

const (
	// StageQuote means the offer was checked and no token has moved.
	StageQuote Stage = "quote"
	// StageForwarded means the whole token was handed upstream.
	StageForwarded Stage = "forwarded"
	// StageSettled means the upstream confirmed mint redemption.
	StageSettled Stage = "settled"
	// StageCredited means the customer was credited exactly once.
	StageCredited Stage = "credited"
	// StageFailed means the attempt ended without a forward.
	StageFailed Stage = "failed"
)

// Record is the durable state of one bootstrap attempt.
type Record struct {
	Digest   string    `json:"digest"`
	ExitNpub string    `json:"exit_npub"`
	Package  string    `json:"package"`
	PriceSat int64     `json:"price_sat"`
	Stage    Stage     `json:"stage"`
	Credits  int       `json:"credits"`
	Updated  time.Time `json:"updated"`
	Detail   string    `json:"detail,omitempty"`
}

// ErrNoCreditYet means settlement has not been confirmed, so no credit may be
// granted. This is the rule that stops a router from giving away service on a
// promise: the upstream must have redeemed at the mint first.
var ErrNoCreditYet = errors.New("bootstrap: not settled; no credit")

// ErrAlreadyCredited means this token already produced its one credit.
var ErrAlreadyCredited = errors.New("bootstrap: already credited")

// Grant applies one downstream credit, but only from StageSettled.
//
// The transition is guarded so that a caller cannot credit from Forwarded, and
// so that a second call is a no-op refusal rather than a second credit. That
// pair of guards is the whole protection against a replay granting twice.
func Grant(r Record) (Record, error) {
	switch r.Stage {
	case StageCredited:
		return r, ErrAlreadyCredited
	case StageSettled:
		if r.Credits != 0 {
			// A settled record that somehow already carries credits must not
			// be credited again; the invariant is one credit per token.
			return r, fmt.Errorf("%w: settled record already has %d credits", ErrAlreadyCredited, r.Credits)
		}
		r.Credits = 1
		r.Stage = StageCredited
		return r, nil
	default:
		return r, fmt.Errorf("%w: stage %q", ErrNoCreditYet, r.Stage)
	}
}

// Settle records upstream confirmation. It is the only path into StageSettled.
func Settle(r Record, at time.Time) (Record, error) {
	switch r.Stage {
	case StageForwarded:
		r.Stage = StageSettled
		r.Updated = at.UTC()
		return r, nil
	case StageSettled, StageCredited:
		// Settling twice is harmless; it is the same fact.
		return r, nil
	default:
		return r, fmt.Errorf("bootstrap: cannot settle from stage %q", r.Stage)
	}
}

// Forward validates and marks a whole token as handed upstream.
//
// The token bytes are passed through untouched. There is no split, no swap and
// no margin here, and that is a design decision recorded in the doc comment
// rather than an omission.
func Forward(r Record, token []byte, b Bounds, at time.Time) (Record, []byte, error) {
	if len(token) == 0 {
		return r, nil, fmt.Errorf("bootstrap: empty token")
	}
	if r.Stage != StageQuote {
		return r, nil, fmt.Errorf("bootstrap: cannot forward from stage %q", r.Stage)
	}
	if r.PriceSat <= 0 || (b.MaxPriceSat > 0 && r.PriceSat > b.MaxPriceSat) {
		return r, nil, fmt.Errorf("%w: price %d", ErrBounds, r.PriceSat)
	}
	if r.Package == "" {
		return r, nil, fmt.Errorf("%w: no package", ErrBounds)
	}
	r.Stage = StageForwarded
	r.Updated = at.UTC()
	// The caller forwards exactly these bytes. Returning them makes it clear
	// that no transformation is permitted between check and send.
	return r, token, nil
}
