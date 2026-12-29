package mining

import (
	"fmt"
	"math"
	"sync"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// creditState is the cumulative credit granted to one MAC. The caps in
// MiningStratumV1Config are applied here so a client cannot mint unlimited
// access even with a valid high-difficulty share stream.
type creditState struct {
	bytes  uint64
	millis uint64
}

// Ledger converts difficulty-weighted accepted shares into local session
// credit (bytes or milliseconds) and enforces the per-MAC caps. It is
// deliberately independent of NDS/merchant: the SessionCreditor adapter is
// injected, which keeps the arithmetic testable without a router.
type Ledger struct {
	cfg      config_manager.MiningStratumV1Config
	creditor SessionCreditor
	mu       sync.Mutex
	states   map[string]*creditState
}

// NewLedger builds a credit ledger. A nil creditor is accepted (shares still
// count but no session is credited), which is useful for dry-run tests.
func NewLedger(cfg config_manager.MiningStratumV1Config, creditor SessionCreditor) *Ledger {
	return &Ledger{cfg: cfg, creditor: creditor, states: make(map[string]*creditState)}
}

// Apply grants credit for an accepted share of the given assigned difficulty.
// It returns the actual bytes/millis granted (after caps) and whether anything
// was granted. A share below MinShareDifficulty or with both rates at zero
// grants nothing.
func (l *Ledger) Apply(macAddress string, difficulty float64) (bytes uint64, millis uint64, credited bool, err error) {
	if macAddress == "" || difficulty <= 0 {
		return 0, 0, false, nil
	}
	if difficulty < l.cfg.MinShareDifficulty {
		return 0, 0, false, nil
	}
	if l.cfg.CreditBytesPerDifficulty == 0 && l.cfg.CreditMillisPerDifficulty == 0 {
		return 0, 0, false, nil
	}
	bytes = uint64(math.Floor(difficulty * float64(l.cfg.CreditBytesPerDifficulty)))
	millis = uint64(math.Floor(difficulty * float64(l.cfg.CreditMillisPerDifficulty)))
	if bytes == 0 && millis == 0 {
		return 0, 0, false, nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	state := l.states[macAddress]
	if state == nil {
		state = &creditState{}
		l.states[macAddress] = state
	}
	if l.cfg.MaxSessionCreditBytes > 0 {
		remaining := uint64(0)
		if state.bytes < l.cfg.MaxSessionCreditBytes {
			remaining = l.cfg.MaxSessionCreditBytes - state.bytes
		}
		if bytes > remaining {
			bytes = remaining
		}
	}
	if l.cfg.MaxSessionCreditMillis > 0 {
		remaining := uint64(0)
		if state.millis < l.cfg.MaxSessionCreditMillis {
			remaining = l.cfg.MaxSessionCreditMillis - state.millis
		}
		if millis > remaining {
			millis = remaining
		}
	}
	if bytes == 0 && millis == 0 {
		return 0, 0, false, nil
	}
	if l.creditor != nil {
		if err := l.creditor.CreditSession(macAddress, bytes, millis); err != nil {
			return 0, 0, false, fmt.Errorf("credit session %s: %w", macAddress, err)
		}
	}
	state.bytes += bytes
	state.millis += millis
	return bytes, millis, true, nil
}

// TotalFor returns the cumulative credited bytes/millis for a MAC (tests and
// diagnostics).
func (l *Ledger) TotalFor(macAddress string) (bytes uint64, millis uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if state := l.states[macAddress]; state != nil {
		return state.bytes, state.millis
	}
	return 0, 0
}
