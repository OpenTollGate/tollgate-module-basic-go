// Package uplink implements the seller side of UPLINK-01: a local, read-only
// evidence envelope, and the fail-closed policy that reads it before selling.
//
// The package exists to keep four observations apart that are routinely
// conflated: settlement (did the money move), entitlement (what was bought),
// delivery (does a customer packet actually reach a destination through the
// selected path) and policy (should we sell). Only delivery is measured here.
// A probe in this package is always bound to a source address, so a healthy
// router uplink cannot be mistaken for a working customer path.
package uplink

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// SchemaVersion is the envelope revision this package emits and reads.
const SchemaVersion = "1"

// DeliveryState is the only conclusion policy is allowed to draw about
// delivery. Deliberately coarse: thresholds belong in policy, not protocol.
type DeliveryState string

const (
	// StateUnknown means no usable observation was obtained. It is not "down":
	// down is a measurement, unknown is the absence of one. Both block sales.
	StateUnknown  DeliveryState = "unknown"
	StateUp       DeliveryState = "up"
	StateDegraded DeliveryState = "degraded"
	StateDown     DeliveryState = "down"
)

// StepResult is one probe step. Bytes and TimeMS are zero when OK is false.
type StepResult struct {
	OK     bool  `json:"ok"`
	TimeMS int64 `json:"time_ms"`
	Bytes  int64 `json:"bytes,omitempty"`
}

// CustomerPath is the seller's own active measurement toward the customer.
// It is the only member that may raise DeliveryState.
type CustomerPath struct {
	EndpointClass string     `json:"endpoint_class"`
	AddressFamily string     `json:"address_family"`
	DNS           StepResult `json:"dns"`
	TCP           StepResult `json:"tcp"`
	HTTP          StepResult `json:"http"`
	Attempts      int        `json:"attempts"`
}

// Source identifies the producer of the envelope, not the upstream.
type Source struct {
	Implementation string `json:"implementation"`
	Version        string `json:"version"`
}

// Entitlement is what the seller believes it purchased upstream. It is not
// delivery and must never raise DeliveryState.
type Entitlement struct {
	Package string `json:"package,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
	Until   string `json:"until,omitempty"`
}

// Settlement is evidence that the upstream was paid. Deliberately opaque: a
// shape here would prejudge the payment rail.
type Settlement struct {
	Ref    string `json:"ref,omitempty"`
	Method string `json:"method,omitempty"`
}

// NativeDiagnostics is the implementation's own link-layer view. It is a
// different observation from CustomerPath and must never be merged into it.
type NativeDiagnostics struct {
	LinkUp       *bool  `json:"link_up,omitempty"`
	Carrier      *bool  `json:"carrier,omitempty"`
	DefaultRoute *bool  `json:"default_route,omitempty"`
	Note         string `json:"note,omitempty"`
}

// Envelope is the neutral local document. Field meanings, units and freshness
// rules are UPLINK-01; this struct is one implementation's encoding of them.
type Envelope struct {
	SchemaVersion     string            `json:"schema_version"`
	Source            Source            `json:"source"`
	PathID            string            `json:"path_id"`
	BootID            string            `json:"boot_id"`
	ConfigGeneration  int64             `json:"config_generation"`
	ObservedAt        string            `json:"observed_at"`
	ValidForMS        int64             `json:"valid_for_ms"`
	DeliveryState     DeliveryState     `json:"delivery_state"`
	CustomerPath      CustomerPath      `json:"customer_path"`
	NativeDiagnostics NativeDiagnostics `json:"native_diagnostics"`
	Entitlement       *Entitlement      `json:"entitlement"`
	Settlement        *Settlement       `json:"settlement"`
}

// ErrEmptyEnvelope is returned for an envelope that carries no usable
// observation. A zero value is not "up" and must not be treated as such.
var ErrEmptyEnvelope = errors.New("uplink: envelope carries no observation")

// ErrSchemaVersion is returned for an envelope this package cannot interpret.
var ErrSchemaVersion = errors.New("uplink: unsupported schema_version")

// Freshness reports whether the envelope's observation is still valid at now.
//
// An envelope is stale when now is past ObservedAt + ValidForMS, when
// ValidForMS is not positive, when ObservedAt is unparseable, or when the
// caller's expected boot/config identity no longer matches. A stale envelope
// is not down: it is unknown, and unknown blocks new sales.
func (e Envelope) Freshness(now time.Time) Freshness {
	if e.ValidForMS <= 0 {
		return Freshness{State: StateStale, Reason: "valid_for_ms not positive"}
	}
	if e.ObservedAt == "" {
		return Freshness{State: StateStale, Reason: "observed_at missing"}
	}
	observed, err := time.Parse(time.RFC3339, e.ObservedAt)
	if err != nil {
		return Freshness{State: StateStale, Reason: "observed_at unparseable"}
	}
	// Reject future evidence rather than extending validity after clock rollback.
	if observed.After(now) {
		return Freshness{State: StateStale, Reason: "observed_at is in the future"}
	}
	// Validate before multiplying: overflow can wrap to a positive duration.
	const maxDurationMS = int64(1<<63-1) / int64(time.Millisecond)
	if e.ValidForMS > maxDurationMS {
		return Freshness{State: StateStale, Reason: "valid_for_ms overflows duration"}
	}
	deadline := observed.Add(time.Duration(e.ValidForMS) * time.Millisecond)
	if now.After(deadline) {
		return Freshness{
			State:  StateStale,
			Reason: "stale: observed_at+" + strconv.FormatInt(e.ValidForMS, 10) + "ms has passed",
		}
	}
	return Freshness{State: StateFresh, Reason: ""}
}

// FreshnessState distinguishes a fresh observation from one that has expired.
type FreshnessState string

const (
	StateFresh FreshnessState = "fresh"
	StateStale FreshnessState = "stale"
)

// Freshness is the result of evaluating an envelope's validity window.
type Freshness struct {
	State  FreshnessState
	Reason string
}

// Valid reports whether the observation may be used for a decision.
func (f Freshness) Valid() bool { return f.State == StateFresh }

// SameIdentity reports whether the envelope was produced by the same
// boot/config generation the caller expects. A restart or a configuration
// change invalidates prior evidence: the new process inherits nothing.
func (e Envelope) SameIdentity(bootID string, configGeneration int64) bool {
	return e.BootID != "" && e.BootID == bootID && e.ConfigGeneration == configGeneration
}

// ErrNoCustomerPath is returned when the envelope has no customer-path
// observation at all, which cannot be up regardless of other fields.
var ErrNoCustomerPath = errors.New("uplink: no customer_path observation")

// DeriveDeliveryState computes delivery_state from customer_path alone.
//
// The monotonicity rule from UPLINK-01: all three steps ok -> up; some ok ->
// degraded; none ok but a result was obtained -> down; no usable result ->
// unknown. Native diagnostics, entitlement and settlement are not inputs, by
// construction: they are not parameters of this function.
func DeriveDeliveryState(cp CustomerPath) DeliveryState {
	if cp.Attempts <= 0 {
		return StateUnknown
	}
	oks := 0
	for _, s := range []StepResult{cp.DNS, cp.TCP, cp.HTTP} {
		if s.OK {
			oks++
		}
	}
	switch oks {
	case 3:
		return StateUp
	case 0:
		return StateDown
	default:
		return StateDegraded
	}
}

// Validate checks the envelope is well formed enough to be read. It does not
// decide policy; policy is Gate's job.
func (e Envelope) Validate() error {
	if e.SchemaVersion == "" {
		return ErrEmptyEnvelope
	}
	if e.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: got %q want %q", ErrSchemaVersion, e.SchemaVersion, SchemaVersion)
	}
	if e.PathID == "" {
		return ErrNoCustomerPath
	}
	if e.DeliveryState == "" {
		return ErrEmptyEnvelope
	}
	return nil
}

// Marshal renders the envelope as the document other implementations read.
func (e Envelope) Marshal() ([]byte, error) {
	return json.Marshal(e)
}
