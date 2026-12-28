package uplink

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// NativeStatus is the subset of a native client's status file this adapter
// understands. It is deliberately small: everything here is *reported*, and
// reported evidence must never be able to authorise a sale.
//
// The shape mirrors the `key=value`, one-per-line status document that
// fips-exit-client writes. Only keys listed here are read; unknown keys are
// ignored so a client can add fields without breaking this adapter.
type NativeStatus struct {
	// PID is the client process, used to notice a restart.
	PID int
	// ExitNpub is the exit the client is connected to.
	ExitNpub string
	// Mode is the client's own mode string, e.g. "network".
	Mode string
	// ToExitBytes and FromExitBytes are cumulative counters.
	ToExitBytes   int64
	FromExitBytes int64
	// LastToExit is the last time a packet was sent toward the exit.
	LastToExit time.Time
	// LastFromExit is the last time anything arrived from the exit.
	LastFromExit time.Time
	// Updated is when the client last wrote the file.
	Updated time.Time
	// Present records which keys were actually there, so a caller can
	// distinguish "zero" from "not reported".
	Present map[string]bool
}

// ErrNoNativeStatus means no native status file was readable. That is not an
// error condition in the sense of a bug: a router with no native client is a
// normal router, and it simply has no reported evidence.
var ErrNoNativeStatus = errors.New("uplink: no native status")

// ParseNativeStatus reads the native client's status document.
//
// Timestamps are unix seconds. Counters are decimal integers. Anything that
// does not parse is dropped from Present rather than defaulted to zero, since
// a defaulted zero would look like "this client has carried nothing", which is
// a much stronger claim than "this client did not say".
func ParseNativeStatus(b []byte, now time.Time) (NativeStatus, error) {
	s := NativeStatus{Present: map[string]bool{}}
	if len(bytes.TrimSpace(b)) == 0 {
		return s, ErrNoNativeStatus
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 4096), 64*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if v == "" {
			continue
		}
		switch k {
		case "pid":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				s.PID = n
				s.Present[k] = true
			}
		case "exit_npub":
			s.ExitNpub = v
			s.Present[k] = true
		case "mode":
			s.Mode = v
			s.Present[k] = true
		case "to_exit_bytes":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
				s.ToExitBytes = n
				s.Present[k] = true
			}
		case "from_exit_bytes":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
				s.FromExitBytes = n
				s.Present[k] = true
			}
		case "last_to_exit":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				s.LastToExit = time.Unix(n, 0).UTC()
				s.Present[k] = true
			}
		case "last_from_exit":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				s.LastFromExit = time.Unix(n, 0).UTC()
				s.Present[k] = true
			}
		case "updated":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				s.Updated = time.Unix(n, 0).UTC()
				s.Present[k] = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return NativeStatus{}, fmt.Errorf("uplink: native status: %w", err)
	}
	if len(s.Present) == 0 {
		return NativeStatus{}, ErrNoNativeStatus
	}
	return s, nil
}

// Evidence converts the reported status into snapshot evidence.
//
// Every result here has Measured=false. A native client that says "I am
// connected" is a report; it is not this router observing that the customer's
// packets cross. Decide ignores these entries for that reason.
func (s NativeStatus) Evidence(now time.Time, validFor time.Duration) []Evidence {
	var out []Evidence
	ms := int64(validFor / time.Millisecond)
	if ms <= 0 {
		ms = 1
	}
	add := func(name string, ok bool, outcome Outcome, bytes int64, detail string, at time.Time) {
		if !ok {
			return
		}
		if at.IsZero() {
			at = now
		}
		out = append(out, Evidence{
			Source:     "fips-exit-client",
			Name:       name,
			Measured:   false,
			ObservedAt: at.UTC(),
			ValidForMS: ms,
			Outcome:    outcome,
			Bytes:      bytes,
			Detail:     detail,
		})
	}
	add("client-mode", s.Present["mode"], OutcomeCarrying, 0, s.Mode, s.Updated)
	// The client's counters are the exit's own accounting, relayed: they show
	// the tunnel carried *something*, and are useful for explaining, but they
	// are not a measurement of this router's customer path.
	add("client-to-exit", s.Present["to_exit_bytes"], OutcomeCarrying, s.ToExitBytes, "reported cumulative", s.LastToExit)
	add("client-from-exit", s.Present["from_exit_bytes"], OutcomeCarrying, s.FromExitBytes, "reported cumulative", s.LastFromExit)
	if s.Present["updated"] {
		out = append(out, Evidence{
			Source:     "fips-exit-client",
			Name:       "client-updated",
			Measured:   false,
			ObservedAt: s.Updated.UTC(),
			ValidForMS: ms,
			Outcome:    OutcomeCarrying,
			Detail:     fmt.Sprintf("exit %s pid %d", shortNpub(s.ExitNpub), s.PID),
		})
	}
	return out
}

// shortNpub abbreviates a bech32 public key for a log line without pretending
// to be a full identifier.
func shortNpub(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:10] + "…" + s[len(s)-4:]
}
