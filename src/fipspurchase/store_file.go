package fipspurchase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// FileIntentStore persists intents atomically so that a crash between recording
// and invoking cannot lose the record, and a crash mid-write cannot corrupt it.
type FileIntentStore struct {
	Dir string
}

// fileRecord is the on-disk shape. It carries the intent plus its state so that a
// closed intent is distinguishable from one still awaiting reconciliation.
type fileRecord struct {
	Intent
	Action Action     `json:"action,omitempty"`
	Closed *time.Time `json:"closed_at,omitempty"`
}

func (s FileIntentStore) path(tokenID string) string {
	return filepath.Join(s.Dir, tokenID+".json")
}

// Put creates an intent exclusively and fsyncs the file and directory.
// An existing key is never replaced, even if its contents are identical.
// Provision Dir and its parents durably before use; MkdirAll does not sync parents.
func (s FileIntentStore) Put(_ context.Context, intent Intent) error {
	if err := intent.Validate(); err != nil {
		return err
	}
	if s.Dir == "" {
		return fmt.Errorf("fipspurchase: no state directory")
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("fipspurchase: create state dir: %w", err)
	}
	raw, err := json.Marshal(fileRecord{Intent: intent})
	if err != nil {
		return fmt.Errorf("fipspurchase: marshal intent: %w", err)
	}
	tmp, err := os.CreateTemp(s.Dir, ".intent-*.json")
	if err != nil {
		return fmt.Errorf("fipspurchase: create temp intent: %w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fipspurchase: write intent: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fipspurchase: sync intent: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("fipspurchase: close intent: %w", err)
	}
	if err := os.Link(name, s.path(intent.TokenID)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrRecoveryRequired
		}
		return fmt.Errorf("fipspurchase: publish intent: %w", err)
	}
	return s.syncDir()
}

// syncDir persists publication of the record name before any invocation.
func (s FileIntentStore) syncDir() error {
	dir, err := os.Open(s.Dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Get returns the recorded intent.
func (s FileIntentStore) Get(_ context.Context, tokenID string) (Intent, error) {
	raw, err := os.ReadFile(s.path(tokenID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Intent{}, ErrNoIntent
		}
		return Intent{}, fmt.Errorf("fipspurchase: read intent: %w", err)
	}
	var rec fileRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return Intent{}, fmt.Errorf("fipspurchase: intent is unreadable: %w", err)
	}
	if rec.Closed != nil || rec.Action != "" {
		return Intent{}, ErrIntentClosed
	}
	return rec.Intent, nil
}

// Close records the terminal action for an intent. It refuses an in-flight
// action: only complete or abort end an intent.
func (s FileIntentStore) Close(ctx context.Context, tokenID string, action Action) error {
	store, release, err := s.Own(ctx, tokenID)
	if err != nil {
		return err
	}
	defer release()
	return store.Close(ctx, tokenID, action)
}

func (s FileIntentStore) closeOwned(ctx context.Context, tokenID string, action Action) error {
	if action != ActionComplete && action != ActionAbort {
		return fmt.Errorf("fipspurchase: %q is not a terminal action", action)
	}
	intent, err := s.Get(ctx, tokenID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	raw, err := json.Marshal(fileRecord{Intent: intent, Action: action, Closed: &now})
	if err != nil {
		return fmt.Errorf("fipspurchase: marshal closed intent: %w", err)
	}
	tmp, err := os.CreateTemp(s.Dir, ".intent-*.json")
	if err != nil {
		return fmt.Errorf("fipspurchase: create temp intent: %w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fipspurchase: write closed intent: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fipspurchase: sync closed intent: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("fipspurchase: close temp: %w", err)
	}
	if err := os.Rename(name, s.path(tokenID)); err != nil {
		return err
	}
	return s.syncDir()
}
