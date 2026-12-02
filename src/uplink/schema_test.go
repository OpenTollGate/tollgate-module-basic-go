package uplink

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func carrying(name string, at time.Time, valid time.Duration, bytes int64) Evidence {
	return Evidence{
		Source: "probe", Name: name, Measured: true,
		ObservedAt: at, ValidForMS: int64(valid / time.Millisecond),
		Outcome: OutcomeCarrying, Bytes: bytes,
	}
}

// The single most important property: nothing that is not a fresh, carrying,
// payload-bearing measurement may allow a sale.
func TestDecideFailsClosed(t *testing.T) {
	fresh := carrying("https-payload", t0.Add(-5*time.Second), time.Minute, 512)
	req := Required{"https-payload"}

	for _, tc := range []struct {
		name string
		snap Snapshot
		now  time.Time
		want string // required Reason prefix; "" means allowed
	}{
		{"healthy", Snapshot{SchemaVersion: 1, Evidence: []Evidence{fresh}}, t0, ""},
		{"no evidence", Snapshot{SchemaVersion: 1}, t0, "evidence-unknown"},
		{"empty required", Snapshot{SchemaVersion: 1, Evidence: []Evidence{fresh}}, t0, "no-required-probes"},
		{"stale", Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("https-payload", t0.Add(-10*time.Minute), time.Minute, 512)}}, t0, "evidence-stale"},
		{"exactly at validity edge is still usable", Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("https-payload", t0.Add(-time.Minute), time.Minute, 512)}}, t0, ""},
		{"one nanosecond past is not", Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("https-payload", t0.Add(-time.Minute-time.Nanosecond), time.Minute, 512)}}, t0, "evidence-stale"},
		{"zero validity is never usable", Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("https-payload", t0, 0, 512)}}, t0, "evidence-stale"},
		{"zero bytes is not delivery", Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("https-payload", t0, time.Minute, 0)}}, t0, "not-carrying"},
		{"degraded", Snapshot{SchemaVersion: 1, Evidence: []Evidence{{Source: "probe", Name: "https-payload", Measured: true, ObservedAt: t0, ValidForMS: 60000, Outcome: OutcomeDegraded}}}, t0, "not-carrying"},
		{"no path", Snapshot{SchemaVersion: 1, Evidence: []Evidence{{Source: "probe", Name: "https-payload", Measured: true, ObservedAt: t0, ValidForMS: 60000, Outcome: OutcomeNoPath}}}, t0, "not-carrying"},
		{"future timestamp cannot be trusted", Snapshot{SchemaVersion: 1, Evidence: []Evidence{carrying("https-payload", t0.Add(time.Minute), time.Minute, 512)}}, t0, "evidence-stale"},
		{"reported evidence cannot authorise", Snapshot{SchemaVersion: 1, Evidence: []Evidence{{Source: "fips-exit-client", Name: "https-payload", Measured: false, ObservedAt: t0, ValidForMS: 60000, Outcome: OutcomeCarrying, Bytes: 999999}}}, t0, "evidence-unknown"},
		{"duplicate measurements refuse to pick", Snapshot{SchemaVersion: 1, Evidence: []Evidence{fresh,
			{Source: "probe", Name: "https-payload", Measured: true, ObservedAt: t0, ValidForMS: 60000, Outcome: OutcomeDegraded}}}, t0, "conflicting-evidence"},
		{"one of two required probes missing", Snapshot{SchemaVersion: 1, Evidence: []Evidence{fresh}}, t0, "evidence-unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			required := req
			if tc.name == "empty required" {
				required = nil
			}
			if tc.name == "one of two required probes missing" {
				required = Required{"https-payload", "dns"}
			}
			got := Decide(tc.snap, required, tc.now)
			if tc.want == "" {
				if !got.Allowed {
					t.Fatalf("expected allowed, got %+v", got)
				}
				return
			}
			if got.Allowed {
				t.Fatalf("expected denial %q, got allowed", tc.want)
			}
			if len(got.Reason) < len(tc.want) || got.Reason[:len(tc.want)] != tc.want {
				t.Fatalf("reason = %q, want prefix %q", got.Reason, tc.want)
			}
		})
	}
}

// A zero Verdict must deny: a caller that forgets to initialise fails closed.
func TestZeroVerdictDenies(t *testing.T) {
	var v Verdict
	if v.Allowed {
		t.Fatal("zero Verdict allowed a sale")
	}
}

// Reported evidence explains, but never overrides a failed measurement.
func TestReportedEvidenceCannotOverrideFailure(t *testing.T) {
	s := Snapshot{SchemaVersion: 1, Evidence: []Evidence{
		{Source: "probe", Name: "https-payload", Measured: true, ObservedAt: t0, ValidForMS: 60000, Outcome: OutcomeDegraded, Detail: "short body"},
	}}
	s.Reported = []ReportedEntitlement{{Source: "fips-exit-client", AllotmentBytes: 1 << 30, ObservedAt: t0, ValidForMS: 60000}}
	v := Decide(s, Required{"https-payload"}, t0)
	if v.Allowed {
		t.Fatal("reported allowance overrode a failed probe")
	}
}

func TestParseRejectsNewerMajorAndKeepsAdditive(t *testing.T) {
	if _, err := Parse([]byte(`{"schema_version":2}`)); !errors.Is(err, ErrSchema) {
		t.Fatalf("newer major accepted: %v", err)
	}
	if _, err := Parse(nil); !errors.Is(err, ErrNoEvidence) {
		t.Fatalf("empty accepted: %v", err)
	}
	// A newer writer that only *adds* fields must still be readable.
	b := []byte(`{"schema_version":1,"path_id":"wan0","future_field":123,"evidence":[{"source":"probe","name":"https-payload","measured":true,"observed_at":"2026-12-03T11:59:55Z","valid_for_ms":60000,"outcome":"carrying","bytes":512}]}`)
	s, err := Parse(b)
	if err != nil {
		t.Fatalf("additive field rejected: %v", err)
	}
	if v := Decide(s, Required{"https-payload"}, t0); !v.Allowed {
		t.Fatalf("additive document not usable: %+v", v)
	}
}

func TestParseRejectsNamelessEvidence(t *testing.T) {
	if _, err := Parse([]byte(`{"schema_version":1,"evidence":[{"measured":true}]}`)); err == nil {
		t.Fatal("nameless evidence accepted")
	}
}

// Round-tripping must not lose the distinction between measured and reported.
func TestSnapshotRoundTripPreservesProvenance(t *testing.T) {
	s := Snapshot{SchemaVersion: 1, PathID: "fips", Evidence: []Evidence{
		carrying("https-payload", t0, time.Minute, 512),
		{Source: "fips-exit-client", Name: "client-mode", Measured: false, ObservedAt: t0, ValidForMS: 60000, Outcome: OutcomeCarrying, Detail: "network"},
	}}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	var measured, reported int
	for _, e := range back.Evidence {
		if e.Measured {
			measured++
		} else {
			reported++
		}
	}
	if measured != 1 || reported != 1 {
		t.Fatalf("provenance lost: %d measured, %d reported", measured, reported)
	}
}

func TestEvidenceUsableRejectsNegativeAge(t *testing.T) {
	e := carrying("x", t0.Add(time.Hour), time.Minute, 1)
	if e.Usable(t0) {
		t.Fatal("future evidence treated as fresh")
	}
}
