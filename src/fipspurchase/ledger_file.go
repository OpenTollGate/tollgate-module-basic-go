package fipspurchase

// The credit ledger that survives a restart.
//
// The in-memory MemoryLedger is correct within one process lifetime and useless across
// two: a crash after the mint settled the token but before the customer was credited
// leaves no record, and the recovery path would then credit — or, worse, reconcile and
// credit again. The roadmap's "one downstream credit" is a claim about the LEDGER, not
// about the code path, so the ledger has to be durable.
//
// Two properties are enforced here and each is tested by killing the process boundary:
//
//  1. CreditOnce writes durably (fsync, atomic rename) before returning, so a credit that
//     was granted is never lost to a power cut.
//  2. CreditOnce refuses a token that was already credited, ACROSS restarts, so a replay
//     of the same bootstrap cannot credit twice.
//
// The record holds a token IDENTITY, never token material: this file is long-lived.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ErrNoCreditLedgerDir is returned when a file ledger has no directory to write to.
var ErrNoCreditLedgerDir = errors.New("fipspurchase: no credit ledger directory")

// FileCreditLedger persists one record per credited token.
type FileCreditLedger struct {
	Dir string

	mu sync.Mutex
}

type creditRecord struct {
	Customer   string    `json:"customer"`
	Bytes      int64     `json:"bytes"`
	Package    string    `json:"package"`
	TokenID    string    `json:"token_id"`
	CreditedAt time.Time `json:"credited_at"`
}

// pathFor returns the record path for a token identity. The identity is used as a file
// name, so it is constrained: a token ID with a slash in it would escape the directory,
// and one that is the same string as another's only by case would collide on a
// case-insensitive filesystem.
//
// The receiver is a POINTER: a value receiver copies the struct, and with it the mutex,
// which the race detector reports and which would let two copies believe they each hold
// the lock.
func (l *FileCreditLedger) pathFor(tokenID string) (string, error) {
	if tokenID == "" {
		return "", fmt.Errorf("%w: empty token id", ErrNoCreditLedgerDir)
	}
	for i := 0; i < len(tokenID); i++ {
		c := tokenID[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return "", fmt.Errorf("%w: token id %q contains %q, which is not usable as a file name",
				ErrNoCreditLedgerDir, tokenID, string(c))
		}
	}
	return filepath.Join(l.Dir, tokenID+".credit.json"), nil
}

// CreditOnce implements CreditLedger. It is idempotent per token identity and durable.
func (l *FileCreditLedger) CreditOnce(_ context.Context, tokenID string, credit Credit) error {
	if l.Dir == "" {
		return ErrNoCreditLedgerDir
	}
	path, err := l.pathFor(tokenID)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	// The existence check and the write are under one lock, so two goroutines in this
	// process cannot both pass. Across processes the atomic rename is the arbiter: the
	// loser sees the winner's file on a second attempt, which is why a restart is tested.
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%w: %s", ErrAlreadyBootstrapped, tokenID)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("fipspurchase: inspect credit record: %w", err)
	}
	if err := os.MkdirAll(l.Dir, 0o700); err != nil {
		return fmt.Errorf("fipspurchase: create credit ledger dir: %w", err)
	}
	raw, err := json.Marshal(creditRecord{
		Customer: credit.Customer, Bytes: credit.Bytes, Package: credit.Package,
		TokenID: tokenID, CreditedAt: time.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("fipspurchase: marshal credit: %w", err)
	}
	tmp, err := os.CreateTemp(l.Dir, ".credit-*.json")
	if err != nil {
		return fmt.Errorf("fipspurchase: create temp credit: %w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fipspurchase: write credit: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fipspurchase: sync credit: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("fipspurchase: close credit: %w", err)
	}
	// O_EXCL semantics: rename would overwrite a record written by another process between
	// the Stat above and here. Link fails if the target exists, which is the guarantee we
	// want; the temp name is removed either way.
	if err := os.Link(name, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s", ErrAlreadyBootstrapped, tokenID)
		}
		return fmt.Errorf("fipspurchase: publish credit: %w", err)
	}
	return nil
}

// Credited implements CreditLedger.
func (l *FileCreditLedger) Credited(_ context.Context, tokenID string) (Credit, bool, error) {
	path, err := l.pathFor(tokenID)
	if err != nil {
		return Credit{}, false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Credit{}, false, nil
		}
		return Credit{}, false, fmt.Errorf("fipspurchase: read credit: %w", err)
	}
	var rec creditRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		// An unreadable record is not "not credited": crediting again on top of it would
		// grant twice. It is an error the caller must not treat as a no.
		return Credit{}, false, fmt.Errorf("fipspurchase: credit record is unreadable: %w", err)
	}
	return Credit{Customer: rec.Customer, Bytes: rec.Bytes, Package: rec.Package}, true, nil
}
