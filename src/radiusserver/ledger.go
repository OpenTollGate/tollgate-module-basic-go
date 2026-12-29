// JSONL ledger sink for RADIUS accounting entries.
//
// ────────────────────────────────────────────────────────────────────────
// Attribution: derived from tollgate-auth by Amperstrand (MIT License,
// Copyright (c) 2025 Amperstrand), https://github.com/Amperstrand/tollgate-auth
//
// What is derived: the append-only JSONL format in internal/ledger/ledger.go —
// one JSON object per line, file mode 0600, parent directory 0700, an empty
// Timestamp filled with the current UTC time before marshal, and a single
// append per entry. The on-disk shape is intentionally byte-compatible with
// that ledger so the same tooling (and the PRTA ledger tests) reads either.
//
// What is NOT copied: the ledger's query/report surface (QueryByMAC,
// RevenueSummary, GetActiveSession, ...). This sink only appends; reporting is
// the existing ledger's job, and duplicating a query API here would create a
// second owner of the same facts.
//
// # MIT License
//
// # Copyright (c) 2025 Amperstrand
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.
//
// The combined work is distributed under this repository's GPLv3 license.
// See NOTICE and docs/radius-attribution.md (plan item A0).
// ────────────────────────────────────────────────────────────────────────
//
// This is the one file in the package that performs I/O; the handler above
// stays pure. It never logs and never serializes a secret or a token — an
// AccountingEntry has no such field by construction.
package radiusserver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// JSONLLedger is an append-only accounting sink: one JSON entry per line, at
// the ledger path the caller chooses. It is safe for concurrent use.
type JSONLLedger struct {
	path string
	mu   sync.Mutex
}

// OpenJSONLLedger opens (creating if needed) a JSONL ledger at path. The file
// is 0600 and its parent directory 0700, matching the existing ledger's
// permissions: a ledger is operator-private.
func OpenJSONLLedger(path string) (*JSONLLedger, error) {
	if path == "" {
		return nil, fmt.Errorf("radius: ledger path is empty")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("radius: create ledger directory: %w", err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("radius: open ledger: %w", err)
	}
	f.Close()
	return &JSONLLedger{path: path}, nil
}

// Record appends one entry as a JSON line. A zero Timestamp is filled with the
// current UTC time, matching the existing ledger. json.Encoder writes the
// compact object plus a trailing newline, byte-for-byte the reference's
// Marshal-plus-newline shape, and surfaces a write failure (a full disk, a
// vanished path) as one error rather than a partial line.
func (l *JSONLLedger) Record(entry AccountingEntry) error {
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("radius: open ledger for append: %w", err)
	}
	defer f.Close()
	if err := json.NewEncoder(f).Encode(entry); err != nil {
		return fmt.Errorf("radius: write accounting entry: %w", err)
	}
	return nil
}
