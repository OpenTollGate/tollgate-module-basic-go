// Package uplink defines a small, versioned, implementation-neutral snapshot
// of what a router knows about the path it sells.
//
// The package deliberately holds no networking, no wallet and no tunnel code.
// It is a schema plus the rules for reading it, so that a Go adapter, a Rust
// adapter and a diagnostic file written by a native client can all describe
// the same thing without any of them owning the others' internals.
//
// Two kinds of fact are kept apart everywhere in this package:
//
//   - Measured: produced by this router observing the path it actually sells.
//   - Reported: claimed by a provider (a native client, an exit, a collector).
//
// Only measured evidence may decide whether a new ordinary sale is allowed.
// Reported evidence explains a failure; it never overrides one.
package uplink

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// SchemaVersion is the version of the snapshot document below. Bump it only
// for a breaking change; additive fields within a minor revision must remain
// readable by an older reader, which is why unknown fields are preserved by
// callers rather than rejected here.
const SchemaVersion = 1

// Freshness is how long a measurement stays usable. It is a field of the
// snapshot rather than a constant because a mesh exit, a Wi-Fi uplink and an
// Ethernet uplink do not age at the same rate.
type Freshness struct {
	// ValidFor is how long after ObservedAt a measurement may still be used.
	ValidFor time.Duration `json:"valid_for_ms"`
}

// Outcome is the result of one probe. Every value other than OutcomeCarrying
// is a reason not to start a new ordinary sale.
type Outcome string

const (
	// OutcomeCarrying means a bounded, real payload crossed the path.
	OutcomeCarrying Outcome = "carrying"
	// OutcomeNoPath means the path does not exist or cannot be selected.
	OutcomeNoPath Outcome = "no-path"
	// OutcomeDegraded means the path exists but delivery failed the probe.
	OutcomeDegraded Outcome = "degraded"
	// OutcomeStale means a measurement existed but is too old to use.
	OutcomeStale Outcome = "stale"
	// OutcomeUnknown means no measurement could be made at all.
	OutcomeUnknown Outcome = "unknown"
)

// ProbeEvidenceName is the evidence name a ProbeConfig run reports.
//
// It is exported so the caller's Required list names the same evidence the
// probe produces: naming it differently is a silent failure, because the gate
// then finds no evidence for what it required and denies forever.
const ProbeEvidenceName = "https-payload"

// ProbeResult is one measurement of the customer path.
type ProbeResult struct {
	// Name identifies the probe, e.g. "https-payload", "dns", "ipv4", "ipv6".
	Name string `json:"name"`
	// Outcome is the probe's verdict.
	Outcome Outcome `json:"outcome"`
	// ObservedAt is when the probe finished, in UTC.
	ObservedAt time.Time `json:"observed_at"`
	// Detail is a short, non-sensitive explanation. It must never carry a
	// credential, a token or a full URL with a query string.
	Detail string `json:"detail,omitempty"`
	// Bytes is how many payload bytes actually crossed the path. Zero is
	// meaningful: a probe that answered without carrying payload is not
	// evidence of delivery.
	Bytes int64 `json:"bytes"`
	// LatencyMS is the round trip of the probe, if it completed one.
	LatencyMS int `json:"latency_ms,omitempty"`
}

// Evidence is one named measurement or report.
type Evidence struct {
	// Source says who produced this. "probe" is this router measuring the
	// path it sells; anything else is external and therefore reported.
	Source string `json:"source"`
	// Name is the probe or diagnostic key.
	Name string `json:"name"`
	// Measured is true only for this router's own probes.
	Measured bool `json:"measured"`
	// ObservedAt is when it was produced, in UTC.
	ObservedAt time.Time `json:"observed_at"`
	// ValidForMS is how long it stays usable. A zero value means "not
	// usable", not "valid forever".
	ValidForMS int64 `json:"valid_for_ms"`
	// Outcome summarises the evidence.
	Outcome Outcome `json:"outcome"`
	// Bytes is the payload size, where meaningful.
	Bytes int64 `json:"bytes"`
	// LatencyMS is the round trip of the measurement, where meaningful.
	LatencyMS int `json:"latency_ms,omitempty"`
	// Detail is a short explanation, never a secret.
	Detail string `json:"detail,omitempty"`
}

// Age is how long ago the evidence was produced.
func (e Evidence) Age(now time.Time) time.Duration { return now.Sub(e.ObservedAt) }

// Usable reports whether the evidence is fresh enough to act on at now.
func (e Evidence) Usable(now time.Time) bool {
	if e.ValidForMS <= 0 {
		return false
	}
	age := e.Age(now)
	if age < 0 {
		// Clock moved backwards: cannot be trusted as fresh.
		return false
	}
	return age <= time.Duration(e.ValidForMS)*time.Millisecond
}

// ReportedEntitlement is what a provider claims about the purchased allowance.
// It is never used to allow a sale; it is used to explain one and to warn.
type ReportedEntitlement struct {
	// Source names the provider, e.g. "fips-exit-client".
	Source string `json:"source"`
	// ExitNpub identifies the exit the claim is about, when known.
	ExitNpub string `json:"exit_npub,omitempty"`
	// AllotmentBytes is the claimed remaining allowance. Negative means the
	// provider did not say.
	AllotmentBytes int64 `json:"allotment_bytes"`
	// ObservedAt is when the provider's statement was read.
	ObservedAt time.Time `json:"observed_at"`
	// ValidForMS follows the same "zero is not forever" rule.
	ValidForMS int64 `json:"valid_for_ms"`
	// Detail is a short explanation.
	Detail string `json:"detail,omitempty"`
}

// Snapshot is the whole document. It is written atomically by one process and
// read by others; readers must treat a failed parse as no evidence at all.
type Snapshot struct {
	SchemaVersion int    `json:"schema_version"`
	PathID        string `json:"path_id"`
	BootID        string `json:"boot_id"`
	ConfigGen     uint64 `json:"config_generation"`
	// WrittenAt is when this document was assembled, in UTC.
	WrittenAt time.Time `json:"written_at"`
	// Evidence is ordered by name for stable diffs.
	Evidence []Evidence `json:"evidence"`
	// Reported is optional external context. Never authoritative.
	Reported []ReportedEntitlement `json:"reported,omitempty"`
}

var (
	// ErrNoEvidence means the document parsed but said nothing usable.
	ErrNoEvidence = errors.New("uplink: no evidence")
	// ErrStale means every required measurement was too old.
	ErrStale = errors.New("uplink: evidence stale")
	// ErrUnknown means a required measurement was absent or malformed.
	ErrUnknown = errors.New("uplink: delivery unknown")
	// ErrNotCarrying means a measurement positively failed.
	ErrNotCarrying = errors.New("uplink: path not carrying")
	// ErrSchema means the document's version is not readable by this code.
	ErrSchema = errors.New("uplink: unsupported schema version")
)

// Parse reads a snapshot and rejects what it cannot understand. Unknown JSON
// fields are ignored rather than rejected, so a newer writer that only adds
// fields still reads here; a newer major version does not.
func Parse(b []byte) (Snapshot, error) {
	var s Snapshot
	if len(b) == 0 {
		return s, ErrNoEvidence
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return Snapshot{}, fmt.Errorf("uplink: %w", err)
	}
	if s.SchemaVersion <= 0 {
		return Snapshot{}, ErrSchema
	}
	if s.SchemaVersion > SchemaVersion {
		// A newer writer may express things this reader would misread.
		return Snapshot{}, fmt.Errorf("%w: %d > %d", ErrSchema, s.SchemaVersion, SchemaVersion)
	}
	for i := range s.Evidence {
		if strings.TrimSpace(s.Evidence[i].Name) == "" {
			return Snapshot{}, fmt.Errorf("uplink: evidence %d has no name", i)
		}
	}
	sort.SliceStable(s.Evidence, func(i, j int) bool { return s.Evidence[i].Name < s.Evidence[j].Name })
	return s, nil
}

// Required lists the probe names that must be present and carrying before a
// new ordinary sale may start. It is a field of the policy, not of the schema,
// so an implementation can require more without changing the document.
type Required []string

// Gate decides whether a new ordinary sale may start. It never authorises:
// a zero value of Verdict denies, so a caller that forgets to check fails
// closed rather than open.
type Verdict struct {
	Allowed bool
	// Reason is a stable token suitable for a notice, not a sentence.
	Reason string
	// Explanation is for logs and operators.
	Explanation string
}

// Decide evaluates the snapshot for the required probes at now.
//
// The rules are ordered so that the least ambiguous failure wins. Reported
// evidence is never consulted: a provider saying "I am fine" cannot turn an
// unknown path into a sale.
func Decide(s Snapshot, required Required, now time.Time) Verdict {
	// In-process adapters may construct snapshots without calling Parse.
	// Enforce the version at the decision boundary as well.
	if s.SchemaVersion != SchemaVersion {
		return Verdict{Reason: "unsupported-schema", Explanation: "snapshot schema is unsupported"}
	}
	if len(required) == 0 {
		// No policy configured is not a licence to sell.
		return Verdict{Reason: "no-required-probes", Explanation: "no required probes configured; refusing to sell"}
	}
	byName := make(map[string]Evidence, len(s.Evidence))
	for _, e := range s.Evidence {
		if !e.Measured {
			// Reported evidence is context, not proof.
			continue
		}
		if _, dup := byName[e.Name]; dup {
			// Two measurements of one thing means the document is not a
			// single observation; refuse to pick.
			return Verdict{Reason: "conflicting-evidence", Explanation: "duplicate measured evidence for " + e.Name}
		}
		byName[e.Name] = e
	}
	var stale, unknown, failed string
	for _, name := range required {
		e, ok := byName[name]
		if !ok {
			if unknown == "" {
				unknown = name
			}
			continue
		}
		if !e.Usable(now) {
			if stale == "" {
				stale = name
			}
			continue
		}
		if e.Outcome != OutcomeCarrying {
			if failed == "" {
				failed = name
			}
			continue
		}
		if e.Bytes <= 0 {
			// Answered but carried nothing: the failure mode a ping hides.
			if failed == "" {
				failed = name + " (no payload)"
			}
		}
	}
	switch {
	case failed != "":
		return Verdict{Reason: "not-carrying", Explanation: "probe failed: " + failed}
	case stale != "":
		return Verdict{Reason: "evidence-stale", Explanation: "probe too old: " + stale}
	case unknown != "":
		return Verdict{Reason: "evidence-unknown", Explanation: "no usable probe: " + unknown}
	}
	return Verdict{Allowed: true, Reason: "carrying", Explanation: "all required probes carrying"}
}
