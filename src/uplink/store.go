package uplink

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Store persists a Snapshot so that another process — and the same process
// after a restart — can read it.
//
// The write is atomic: a temporary file in the same directory is renamed over
// the target. A crash therefore leaves either the previous document or the new
// one, never a half-written file that might parse as "carrying" with zeroed
// fields.
type Store struct {
	// Path is the document location.
	Path string
	// BootID identifies this boot. A reader that sees a different BootID must
	// treat every measurement as from before a restart and therefore stale.
	BootID string
}

// Write persists the snapshot atomically. WrittenAt is set here so a caller
// cannot accidentally claim a document is fresh by passing an old time.
func (s Store) Write(snap Snapshot, now time.Time) error {
	if s.Path == "" {
		return fmt.Errorf("uplink: no store path")
	}
	if s.BootID == "" {
		return fmt.Errorf("uplink: no boot id")
	}
	snap.SchemaVersion = SchemaVersion
	snap.BootID = s.BootID
	snap.WrittenAt = now.UTC()
	b, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("uplink: marshal: %w", err)
	}
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("uplink: mkdir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".uplink-*.tmp")
	if err != nil {
		return fmt.Errorf("uplink: temp: %w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }() // no-op after a successful rename
	// The snapshot is not secret, but it is operational state: owner and group
	// read only is enough, and it must not be world-writable.
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("uplink: chmod: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("uplink: write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("uplink: sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("uplink: close: %w", err)
	}
	if err := os.Rename(name, s.Path); err != nil {
		return fmt.Errorf("uplink: rename: %w", err)
	}
	// fsync the directory so the rename itself survives a power cut.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Read loads the snapshot. A missing or unparseable document is no evidence,
// which denies a sale; it is not an error a caller may ignore and then sell.
func (s Store) Read() (Snapshot, error) {
	b, err := os.ReadFile(s.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return Snapshot{}, ErrNoEvidence
		}
		return Snapshot{}, fmt.Errorf("uplink: read: %w", err)
	}
	return Parse(b)
}

// ReadForBoot reads a snapshot and additionally refuses one written by a
// different boot, because counters and probe timings from before a restart
// cannot describe the current path.
func (s Store) ReadForBoot() (Snapshot, error) {
	snap, err := s.Read()
	if err != nil {
		return snap, err
	}
	if s.BootID != "" && snap.BootID != s.BootID {
		return Snapshot{}, fmt.Errorf("%w: written under boot %q, now %q", ErrStale, snap.BootID, s.BootID)
	}
	return snap, nil
}
