package reserve

// Feeding the reserve from a merchant's own wallet balances.
//
// The floor is NOT invented here: `config_manager.MintConfig.MinBalance` already exists
// and already means "the least this mint should hold". Publishing a second threshold
// would create two answers to one question, which is how drift starts.
//
// This file is the seam between `MerchantInterface` and `Reserve`. It is deliberately
// narrow: one method that reads balances, one that reports alarms. Nothing here decides
// whether to sell.

import (
	"context"
	"time"
)

// BalanceSource is the part of the merchant this package needs.
//
// It is an interface of one method rather than a merchant import, so this package stays
// usable by any implementation that can report per-mint balances — including a Rust side
// over the same contract.
type BalanceSource interface {
	GetAllMintBalances() map[string]uint64
}

// MintFloor is one mint and the least it should hold.
type MintFloor struct {
	Mint  string
	Floor uint64
}

// Reporter answers what should be alarmed about right now. It is the only thing a caller
// needs; it never returns a sale decision.
type Reporter interface {
	Report(ctx context.Context) []Alarm
}

// WalletReporter refreshes a Reserve from a merchant's balances and reports.
//
// Refresh happens on every Report rather than on a timer: the caller decides the cadence,
// and a reporter that silently stopped refreshing would present an old balance as
// current — the one failure this package cannot detect for itself.
type WalletReporter struct {
	Source BalanceSource
	Floors []MintFloor
	Now    func() time.Time

	reserve *Reserve
}

// NewWalletReporter builds a reporter over the given floors.
func NewWalletReporter(src BalanceSource, floors []MintFloor, now func() time.Time) *WalletReporter {
	if now == nil {
		now = time.Now
	}
	byMint := make(map[string]uint64, len(floors))
	for _, f := range floors {
		if f.Mint == "" {
			continue
		}
		byMint[f.Mint] = f.Floor
	}
	return &WalletReporter{
		Source:  src,
		Floors:  floors,
		Now:     now,
		reserve: New(Policy{Floors: byMint, Now: now}),
	}
}

// Report refreshes from the source and returns the alarms.
//
// A nil source reports nothing rather than alarming: a reporter with no wallet is a
// deployment that has not wired one, and firing an alarm about that would make the alarm
// channel noise before it ever carries a real signal.
func (w *WalletReporter) Report(context.Context) []Alarm {
	if w == nil || w.Source == nil {
		return nil
	}
	for mint, balance := range w.Source.GetAllMintBalances() {
		w.reserve.Observe(mint, balance)
	}
	return w.reserve.Alarms()
}

// Reserve exposes the last observed state for a dashboard.
func (w *WalletReporter) Reserve() *Reserve {
	if w == nil {
		return nil
	}
	return w.reserve
}

// Funded reports whether anything is held anywhere. It is a question for an operator, and
// no code is required to ask it: the zero-float bootstrap is exactly the case where this
// is false and sales still work.
func (w *WalletReporter) Funded() bool {
	if w == nil || w.reserve == nil {
		return false
	}
	return w.reserve.Funded()
}
