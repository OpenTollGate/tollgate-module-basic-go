package uplink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrNoEvidenceFile is returned when no envelope has been written yet. It is an
// absence of observation, not a failure of the path, and policy treats both the
// same way: no new sales.
var ErrNoEvidenceFile = errors.New("uplink: no evidence file")

// FileEvidenceSource reads the newest envelope from a file written by another
// process — typically the native client, which owns the dataplane and knows the
// path's identity. Reading is the only thing this side does with it.
//
// The reader tolerates a torn write by requiring a complete JSON object: a
// half-written file is an error, and an error is unknown, which blocks sales.
// It never repairs, never infers and never falls back to a default.
type FileEvidenceSource struct {
	Path string
}

// Latest implements EvidenceSource.
func (s FileEvidenceSource) Latest(context.Context) (Envelope, error) {
	if s.Path == "" {
		return Envelope{}, fmt.Errorf("%w: empty path", ErrNoEvidenceFile)
	}
	raw, err := os.ReadFile(filepath.Clean(s.Path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Envelope{}, fmt.Errorf("%w: %s", ErrNoEvidenceFile, s.Path)
		}
		return Envelope{}, fmt.Errorf("uplink: read evidence: %w", err)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Envelope{}, fmt.Errorf("uplink: evidence is not a complete envelope: %w", err)
	}
	return env, nil
}

// WriteEvidence writes an envelope atomically: a temp file in the same
// directory, then a rename. A reader therefore sees either the previous
// envelope or the new one, never a partial document.
//
// The producer of the envelope is the process that measured the path. This
// helper exists so that producer has one correct way to publish, and so tests
// can generate evidence without a router.
func WriteEvidence(path string, env Envelope) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("uplink: create evidence dir: %w", err)
	}
	raw, err := env.Marshal()
	if err != nil {
		return fmt.Errorf("uplink: marshal envelope: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".uplink-*.json")
	if err != nil {
		return fmt.Errorf("uplink: create temp evidence: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("uplink: write evidence: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("uplink: sync evidence: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("uplink: close evidence: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("uplink: publish evidence: %w", err)
	}
	return nil
}

// NewBootID returns an identifier for the current process lifetime. A restarted
// producer must not inherit the previous lifetime's evidence, so the id is
// fresh on every construction; policy compares it against what it expects and
// refuses anything else.
func NewBootID(now time.Time, pid int) string {
	return fmt.Sprintf("%d-%d", now.UnixNano(), pid)
}
