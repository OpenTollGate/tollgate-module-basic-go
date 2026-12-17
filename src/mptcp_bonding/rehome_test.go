package mptcp_bonding

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeProber struct {
	health map[string]Health
	calls  []string
}

func (f *fakeProber) Probe(_ context.Context, p Peer) Health {
	f.calls = append(f.calls, p.ID)
	if h, ok := f.health[p.ID]; ok {
		return h
	}
	return Health{Up: true, RTTMs: 10, CheckedAt: time.Now()}
}

// scriptedProber returns a per-peer sequence, then the default (up). It is
// what lets a test start on a healthy peer and then make it fail.
type scriptedProber struct {
	seq map[string][]Health
	idx map[string]int
}

func (f *scriptedProber) Probe(_ context.Context, p Peer) Health {
	if f.idx == nil {
		f.idx = map[string]int{}
	}
	i := f.idx[p.ID]
	q := f.seq[p.ID]
	if i < len(q) {
		f.idx[p.ID] = i + 1
		return q[i]
	}
	return Health{Up: true, RTTMs: 10, CheckedAt: time.Now()}
}

type recordApplier struct {
	starts     []Peer
	creds      []string
	stops      int
	failStarts map[string]error
}

func (f *recordApplier) Start(_ context.Context, p Peer, credential string) error {
	if f.failStarts != nil {
		if err, ok := f.failStarts[p.ID]; ok {
			return err
		}
	}
	f.starts = append(f.starts, p)
	f.creds = append(f.creds, credential)
	return nil
}

func (f *recordApplier) Stop(context.Context) error {
	f.stops++
	return nil
}

type fakeCreds struct {
	values map[string]string
	fail   map[string]error
	n      int
}

func (f *fakeCreds) Credential(_ context.Context, p Peer) (string, error) {
	f.n++
	if f.fail != nil {
		if err, ok := f.fail[p.ID]; ok {
			return "", err
		}
	}
	if f.values != nil {
		if v, ok := f.values[p.ID]; ok {
			return v, nil
		}
	}
	return "cred-" + p.ID, nil
}

func rehomeConfig() *Config {
	return &Config{
		Enabled: true,
		Policy:  PolicyAll,
		Peers: []Peer{
			{ID: "a", Endpoint: "203.0.113.1:65101", Method: DefaultMethod, Metric: "bytes", PricePerStep: 2, StepSize: 1 << 20},
			{ID: "b", Endpoint: "203.0.113.2:65101", Method: DefaultMethod, Metric: "bytes", PricePerStep: 1, StepSize: 1 << 20},
		},
		Uplinks:     []Uplink{{Interface: "eth1"}, {Interface: "phy1-sta0"}},
		FwMark:      "0x1",
		FwMarkTable: 100,
	}
}

func newTestRehomer(cfg *Config, prober Prober, creds CredentialSource, applier TransportApplier) *Rehomer {
	r := NewRehomer(cfg, prober, creds, applier, DefaultLogger())
	now := time.Now()
	r.now = func() time.Time { return now }
	return r
}

func TestRehomerStartPicksCheapest(t *testing.T) {
	cfg := rehomeConfig()
	applier := &recordApplier{}
	r := newTestRehomer(cfg, &fakeProber{}, &fakeCreds{}, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(applier.starts) != 1 || applier.starts[0].ID != "b" {
		t.Fatalf("starts = %v, want [b]", applier.starts)
	}
	st := r.Status()
	if st.Current == nil || st.Current.ID != "b" || st.LastReason != ReasonInitial {
		t.Fatalf("status = %+v", st)
	}
}

func TestRehomerHealthyCurrentDoesNotSwitch(t *testing.T) {
	cfg := rehomeConfig()
	applier := &recordApplier{}
	prober := &fakeProber{}
	r := newTestRehomer(cfg, prober, &fakeCreds{}, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(applier.starts) != 1 {
		t.Fatalf("a healthy current peer must not switch, starts=%v", applier.starts)
	}
}

func TestRehomerFailureSwitchesAfterThreshold(t *testing.T) {
	cfg := rehomeConfig()
	// Start on a (priority), then make it fail on the third probe. b is
	// cheaper, so it is the replacement.
	cfg.Peers[0].Priority = 10
	applier := &recordApplier{}
	prober := &scriptedProber{seq: map[string][]Health{
		"a": {
			{Up: true, RTTMs: 10, CheckedAt: time.Now()}, // Start
			{Up: false, CheckedAt: time.Now()},           // Tick 1
			{Up: false, CheckedAt: time.Now()},           // Tick 2
			{Up: false, CheckedAt: time.Now()},           // Tick 3
		},
	}}
	r := newTestRehomer(cfg, prober, &fakeCreds{}, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if r.Status().Current.ID != "a" {
		t.Fatalf("expected initial a, got %+v", r.Status().Current)
	}
	for i := 0; i < 3; i++ {
		if err := r.Tick(context.Background()); err != nil {
			t.Fatalf("Tick %d: %v", i, err)
		}
	}
	st := r.Status()
	if st.Current == nil || st.Current.ID != "b" || st.LastReason != ReasonCurrentFailed {
		t.Fatalf("expected failover to b, got %+v", st)
	}
}

func TestRehomerFailedCandidateRestoresOld(t *testing.T) {
	cfg := rehomeConfig()
	cfg.Peers[0].Priority = 10 // start on a, then try the cheap broken b
	applier := &recordApplier{}
	prober := &fakeProber{health: map[string]Health{
		"a": {Up: true, RTTMs: 10, CheckedAt: time.Now()},
		"b": {Up: false, CheckedAt: time.Now()},
	}}
	r := newTestRehomer(cfg, prober, &fakeCreds{}, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Force the cheap but broken peer.
	if err := r.SwitchTo(context.Background(), "b"); err != nil {
		t.Fatalf("SwitchTo: %v", err)
	}
	st := r.Status()
	if st.Current == nil || st.Current.ID != "a" {
		t.Fatalf("old peer was not restored: %+v", st)
	}
	// Starts: a (initial), b (attempt), a (restore).
	if len(applier.starts) != 3 || applier.starts[2].ID != "a" {
		t.Fatalf("starts = %v, want a,b,a", applier.starts)
	}
	found := false
	for _, id := range st.CandidateFailures {
		if id == "b" {
			found = true
		}
	}
	if !found {
		t.Fatalf("broken candidate should be recorded, status=%+v", st)
	}
}

func TestRehomerCredentialFailureMarksPeer(t *testing.T) {
	cfg := rehomeConfig()
	cfg.Peers[0].Priority = 10 // start on a, then try the cheap b
	applier := &recordApplier{}
	creds := &fakeCreds{fail: map[string]error{"b": errors.New("no session")}}
	r := newTestRehomer(cfg, &fakeProber{}, creds, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.SwitchTo(context.Background(), "b"); err == nil {
		t.Fatal("expected a credential error")
	}
	st := r.Status()
	if st.Current == nil || st.Current.ID != "a" {
		t.Fatalf("old peer should stay active: %+v", st)
	}
	found := false
	for _, id := range st.CandidateFailures {
		if id == "b" {
			found = true
		}
	}
	if !found {
		t.Fatalf("credential failure should be recorded: %+v", st)
	}
}

func TestRehomerPerSessionCredentialIsUsedAndNotLeaked(t *testing.T) {
	cfg := rehomeConfig()
	applier := &recordApplier{}
	creds := &fakeCreds{values: map[string]string{"a": "session-a", "b": "session-b"}}
	r := newTestRehomer(cfg, &fakeProber{}, creds, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.SwitchTo(context.Background(), "a"); err != nil {
		t.Fatalf("SwitchTo: %v", err)
	}
	if len(applier.creds) < 2 || applier.creds[len(applier.creds)-1] != "session-a" {
		t.Fatalf("per-session credential not passed to the applier: %v", applier.creds)
	}
	blob, err := json.Marshal(r.Status())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), "session-") {
		t.Fatalf("credential leaked into status: %s", blob)
	}
}

func TestRehomerFailedCandidateIsRetriedAfterTTL(t *testing.T) {
	cfg := rehomeConfig()
	cfg.Peers[0].Priority = 10
	applier := &recordApplier{}
	prober := &fakeProber{health: map[string]Health{
		"a": {Up: true, RTTMs: 10, CheckedAt: time.Now()},
		"b": {Up: false, CheckedAt: time.Now()},
	}}
	r := newTestRehomer(cfg, prober, &fakeCreds{}, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.SwitchTo(context.Background(), "b"); err != nil {
		t.Fatalf("SwitchTo: %v", err)
	}
	now := time.Now()
	r.now = func() time.Time { return now }
	if h := r.healthFor("b"); h.CheckedAt.IsZero() {
		t.Fatal("expected the failed candidate to be recorded")
	}
	later := now.Add(31 * time.Minute)
	r.now = func() time.Time { return later }
	if h := r.healthFor("b"); !h.CheckedAt.IsZero() {
		t.Fatalf("failed candidate should be retried after the TTL, got %+v", h)
	}
}

func TestRehomerDisabledIsNoop(t *testing.T) {
	cfg := &Config{Enabled: false}
	applier := &recordApplier{}
	r := newTestRehomer(cfg, &fakeProber{}, &fakeCreds{}, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("disabled Start: %v", err)
	}
	if err := r.Tick(context.Background()); err != nil {
		t.Fatalf("disabled Tick: %v", err)
	}
	if len(applier.starts) != 0 || applier.stops != 0 {
		t.Fatalf("disabled bond touched the transport: starts=%v stops=%d", applier.starts, applier.stops)
	}
	if r.Status().Enabled {
		t.Fatal("status should report disabled")
	}
}
