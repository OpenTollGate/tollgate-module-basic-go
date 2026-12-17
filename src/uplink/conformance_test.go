package uplink

// The conformance runner.
//
// One vector set lives in testdata/conformance/uplink01-vectors.json and is written for
// ANY implementation, not this one: it is the artifact a Rust or fips-exit adapter is
// expected to read when a shared spec is agreed. This file drives it through the real
// package, which is the only way the file can be evidence rather than decoration — a
// second implementation inside the test would prove only that two copies of my own
// reading agree.
//
// Every case in it must reach the stated verdict. A case that is silently skipped is a
// failure: the loader refuses an unknown field so a vector edited for a different schema
// cannot be ignored by accident.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// conformanceDefaults is the base envelope every case starts from. Only the fields a
// case names are overridden.
type conformanceDefaults struct {
	SchemaVersion      string             `json:"schema_version"`
	Source             Source             `json:"source"`
	PathID             string             `json:"path_id"`
	BootID             string             `json:"boot_id"`
	ConfigGeneration   int64              `json:"config_generation"`
	ObservedAtOffsetMS *int64             `json:"observed_at_offset_ms"`
	ObservedAt         *string            `json:"observed_at"`
	ValidForMS         *int64             `json:"valid_for_ms"`
	DeliveryState      *DeliveryState     `json:"delivery_state"`
	CustomerPath       *CustomerPath      `json:"customer_path"`
	NativeDiagnostics  *NativeDiagnostics `json:"native_diagnostics"`
	Entitlement        *Entitlement       `json:"entitlement"`
	Settlement         *Settlement        `json:"settlement"`
}

// conformanceCase is one row of the vector set. Pointer fields distinguish "not
// mentioned" from "explicitly set to zero/null", which matters: `entitlement: null` is a
// case, `entitlement` absent is not.
type conformanceCase struct {
	Name               string             `json:"name"`
	Note               string             `json:"note"`
	ExpectSell         bool               `json:"expect_sell"`
	ExpectState        string             `json:"expect_state"`
	MustMention        string             `json:"must_mention"`
	AdvanceClockMS     *int64             `json:"advance_clock_ms"`
	SchemaVersion      *string            `json:"schema_version"`
	PathID             *string            `json:"path_id"`
	BootID             *string            `json:"boot_id"`
	ConfigGeneration   *int64             `json:"config_generation"`
	ObservedAtOffsetMS *int64             `json:"observed_at_offset_ms"`
	ObservedAt         *string            `json:"observed_at"`
	ValidForMS         *int64             `json:"valid_for_ms"`
	DeliveryState      *DeliveryState     `json:"delivery_state"`
	CustomerPath       *CustomerPath      `json:"customer_path"`
	NativeDiagnostics  *NativeDiagnostics `json:"native_diagnostics"`
	// Entitlement uses a wrapper so `null` is distinguishable from absent.
	Entitlement nullableEntitlement `json:"entitlement"`
}

type nullableEntitlement struct {
	Present bool
	Value   *Entitlement
}

// UnmarshalJSON records that the key was present, even when its value is null.
func (n *nullableEntitlement) UnmarshalJSON(raw []byte) error {
	n.Present = true
	if string(raw) == "null" {
		n.Value = nil
		return nil
	}
	var e Entitlement
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	n.Value = &e
	return nil
}

type conformanceSeller struct {
	PathID             string `json:"path_id"`
	BootID             string `json:"boot_id"`
	ConfigGeneration   int64  `json:"config_generation"`
	RequireEntitlement bool   `json:"require_entitlement"`
}

type conformanceFile struct {
	About            string              `json:"about"`
	SchemaVersion    string              `json:"schema_version"`
	EnvelopeDefaults conformanceDefaults `json:"envelope_defaults"`
	Seller           conformanceSeller   `json:"seller_expectations"`
	Cases            []conformanceCase   `json:"cases"`
}

// loadConformanceVectors reads the shared vector set.
func loadConformanceVectors(t *testing.T) conformanceFile {
	t.Helper()
	path := filepath.Join("testdata", "conformance", "uplink01-vectors.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read conformance vectors: %v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	// A field this runner does not know is an error: a vector edited for a newer schema
	// must fail loudly here rather than have its new intent silently ignored.
	dec.DisallowUnknownFields()
	var f conformanceFile
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("parse conformance vectors: %v", err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("conformance vectors contain no cases")
	}
	return f
}

// buildEnvelope assembles one case's envelope and the clock it must be judged at.
func buildEnvelope(t *testing.T, f conformanceFile, c conformanceCase, base time.Time) (Envelope, time.Time) {
	t.Helper()
	d := f.EnvelopeDefaults

	env := Envelope{
		SchemaVersion:    d.SchemaVersion,
		Source:           d.Source,
		PathID:           d.PathID,
		BootID:           d.BootID,
		ConfigGeneration: d.ConfigGeneration,
		ValidForMS:       30000,
		DeliveryState:    StateUp,
	}
	offset := int64(-1000)
	if d.ObservedAtOffsetMS != nil {
		offset = *d.ObservedAtOffsetMS
	}
	env.ObservedAt = base.Add(time.Duration(offset) * time.Millisecond).Format(time.RFC3339)
	if d.ValidForMS != nil {
		env.ValidForMS = *d.ValidForMS
	}
	if d.DeliveryState != nil {
		env.DeliveryState = *d.DeliveryState
	}
	if d.CustomerPath != nil {
		env.CustomerPath = *d.CustomerPath
	}
	if d.NativeDiagnostics != nil {
		env.NativeDiagnostics = *d.NativeDiagnostics
	}
	env.Entitlement = d.Entitlement

	// Case overrides.
	if c.SchemaVersion != nil {
		env.SchemaVersion = *c.SchemaVersion
	}
	if c.PathID != nil {
		env.PathID = *c.PathID
	}
	if c.BootID != nil {
		env.BootID = *c.BootID
	}
	if c.ConfigGeneration != nil {
		env.ConfigGeneration = *c.ConfigGeneration
	}
	if c.ObservedAtOffsetMS != nil {
		env.ObservedAt = base.Add(time.Duration(*c.ObservedAtOffsetMS) * time.Millisecond).Format(time.RFC3339)
	}
	if c.ObservedAt != nil {
		env.ObservedAt = *c.ObservedAt
	}
	if c.ValidForMS != nil {
		env.ValidForMS = *c.ValidForMS
	}
	if c.DeliveryState != nil {
		env.DeliveryState = *c.DeliveryState
	}
	if c.CustomerPath != nil {
		env.CustomerPath = *c.CustomerPath
	}
	if c.NativeDiagnostics != nil {
		env.NativeDiagnostics = *c.NativeDiagnostics
	}
	if c.Entitlement.Present {
		env.Entitlement = c.Entitlement.Value
	}

	clock := base
	if c.AdvanceClockMS != nil {
		clock = base.Add(time.Duration(*c.AdvanceClockMS) * time.Millisecond)
	}
	return env, clock
}

// TestConformanceAgainstSharedVectors is the contract test: it drives the shared file
// through the real policy. Any implementation that reads the same file must reach the
// same verdicts, which is what makes the file a contract instead of a private fixture.
func TestConformanceAgainstSharedVectors(t *testing.T) {
	f := loadConformanceVectors(t)
	base := time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)

	seen := map[string]bool{}
	for _, c := range f.Cases {
		if c.Name == "" {
			t.Fatal("a conformance case has no name")
		}
		if seen[c.Name] {
			t.Fatalf("duplicate case name %q", c.Name)
		}
		seen[c.Name] = true
	}

	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			env, clock := buildEnvelope(t, f, c, base)

			// The entitlement authority is synthetic here: this vector set tests the
			// policy's own rules, not an adapter. A case that wants "no entitlement" is
			// expressed by the entitlement field, not by failing this.
			policy, err := NewPolicy(Policy{
				Source:                   staticSource{env},
				Now:                      func() time.Time { return clock },
				ExpectedPathID:           f.Seller.PathID,
				ExpectedBootID:           f.Seller.BootID,
				ExpectedConfigGeneration: f.Seller.ConfigGeneration,
				RequireEntitlement:       f.Seller.RequireEntitlement,
				CheckEntitlement: func(_ context.Context, e Envelope, _ time.Time) error {
					if e.Entitlement == nil {
						return ErrNoEntitlementForConformance
					}
					return nil
				},
			})
			if err != nil {
				t.Fatalf("NewPolicy: %v", err)
			}

			got := policy.AllowSale(context.Background())
			if got.Sell != c.ExpectSell {
				t.Fatalf("expect_sell=%v, got Sell=%v (reason %q)", c.ExpectSell, got.Sell, got.Reason)
			}
			if c.ExpectState != "" && string(got.State) != c.ExpectState {
				t.Fatalf("expect_state=%q, got %q (reason %q)", c.ExpectState, got.State, got.Reason)
			}
			if c.MustMention != "" && !strings.Contains(strings.ToLower(got.Reason), strings.ToLower(c.MustMention)) {
				t.Fatalf("reason %q does not mention %q", got.Reason, c.MustMention)
			}
		})
	}
}

// staticSource is an EvidenceSource over one envelope. It is a map so a case can be
// expressed as "there is no evidence at all" without a second type.
type staticSource []Envelope

func (s staticSource) Latest(context.Context) (Envelope, error) {
	if len(s) == 0 {
		return Envelope{}, ErrNoEvidenceFile
	}
	return s[0], nil
}

// ErrNoEntitlementForConformance marks an absent entitlement for the synthetic checker.
var ErrNoEntitlementForConformance = &conformanceError{"no entitlement"}

type conformanceError struct{ s string }

func (e *conformanceError) Error() string { return e.s }
