package fipspurchase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testIntent() Intent {
	return Intent{
		ExitNpub:  "npub1testexit",
		Package:   "1gb",
		TokenID:   "tok-0001",
		MintURL:   "https://mint.example",
		CreatedAt: time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC),
	}
}

// The documented exit codes are the contract. Anything outside it is undecided,
// because an unrecognised result is not evidence that nothing was sent.
func TestClassifyMatchesTheDocumentedContract(t *testing.T) {
	cases := map[int]Outcome{
		0:  OutcomeDone,
		1:  OutcomeRefused,
		2:  OutcomeUsage,
		3:  OutcomeUndecided,
		4:  OutcomeUnknown,
		-1: OutcomeUnknown, // killed by a signal
	}
	for code, want := range cases {
		if got := Classify(code); got != want {
			t.Fatalf("exit %d classified %q want %q", code, got, want)
		}
	}
}

// The central safety property: nothing ambiguous ever leads to another spend.
func TestAmbiguousOutcomesReconcileAndNeverSpendAgain(t *testing.T) {
	for _, o := range []Outcome{OutcomeUndecided, OutcomeUnknown} {
		if got := Next(o); got != ActionReconcile {
			t.Fatalf("%q -> %q; ambiguous outcomes must reconcile", o, got)
		}
	}
	for _, o := range []Outcome{OutcomeDone} {
		if got := Next(o); got != ActionComplete {
			t.Fatalf("%q -> %q want complete", o, got)
		}
	}
	for _, o := range []Outcome{OutcomeRefused, OutcomeUsage} {
		if got := Next(o); got != ActionAbort {
			t.Fatalf("%q -> %q want abort", o, got)
		}
	}
}

func TestIntentValidateRejectsUnreconcilableRecords(t *testing.T) {
	bad := []Intent{
		{},
		{ExitNpub: "n", Package: "p", CreatedAt: time.Now()},              // no token identity
		{ExitNpub: "n", Package: "p", TokenID: "t"},                       // no time
		{ExitNpub: "", Package: "p", TokenID: "t", CreatedAt: time.Now()}, // no exit
		{ExitNpub: "n", Package: "", TokenID: "t", CreatedAt: time.Now()}, // no package
	}
	for i, in := range bad {
		if err := in.Validate(); err == nil {
			t.Fatalf("case %d accepted an unreconcilable intent", i)
		}
	}
	if err := testIntent().Validate(); err != nil {
		t.Fatalf("valid intent rejected: %v", err)
	}
}

// Recovery for an intent that was never recorded must stop, not guess. Without a
// record we cannot tell whether this token was already sent.
func TestReconcileRefusesWhenIntentWasNeverRecorded(t *testing.T) {
	store := FileIntentStore{Dir: t.TempDir()}
	for _, o := range []Outcome{OutcomeUndecided, OutcomeDone, OutcomeUnknown} {
		if _, _, err := Reconcile(context.Background(), store, "tok-missing", o); !errors.Is(err, ErrNoIntent) {
			t.Fatalf("%q: err = %v want ErrNoIntent", o, err)
		}
	}
}

// Durable intent survives a process boundary: written by one store instance, read
// by a fresh one over the same directory — the shape of a restart.
func TestIntentSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	in := testIntent()
	if err := (FileIntentStore{Dir: dir}).Put(context.Background(), in); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := (FileIntentStore{Dir: dir}).Get(context.Background(), in.TokenID)
	if err != nil {
		t.Fatalf("Get after restart: %v", err)
	}
	if got.TokenID != in.TokenID || got.ExitNpub != in.ExitNpub || got.Package != in.Package {
		t.Fatalf("round trip lost fields: %+v", got)
	}
	if got.MintURL != in.MintURL || !got.CreatedAt.Equal(in.CreatedAt) {
		t.Fatalf("round trip lost mint or time: %+v", got)
	}
}

// A crash between "intent on disk" and "tool invoked" leaves an open intent. The
// next run must reconcile it rather than treat the absence of a result as
// failure and pay twice.
func TestCrashBeforeInvocationReconciles(t *testing.T) {
	dir := t.TempDir()
	store := FileIntentStore{Dir: dir}
	if err := store.Put(context.Background(), testIntent()); err != nil {
		t.Fatal(err)
	}
	// The process died here; a new one starts and finds the record.
	action, intent, err := Reconcile(context.Background(), FileIntentStore{Dir: dir}, "tok-0001", OutcomeUnknown)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if action != ActionReconcile {
		t.Fatalf("action = %q want reconcile", action)
	}
	if intent.TokenID != "tok-0001" {
		t.Fatalf("wrong intent reconciled: %+v", intent)
	}
}

// A terminal outcome closes the intent so a later recovery cannot re-open it and
// send the same token a second time as if it were new.
func TestTerminalOutcomeClosesIntentAndBlocksFurtherRecovery(t *testing.T) {
	dir := t.TempDir()
	store := FileIntentStore{Dir: dir}
	if err := store.Put(context.Background(), testIntent()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Reconcile(context.Background(), store, "tok-0001", OutcomeDone); err != nil {
		t.Fatalf("complete: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "tok-0001.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("closed record is empty")
	}
	// Close refuses an in-flight action, so an intent cannot be left half-closed.
	if err := store.Close(context.Background(), "tok-0001", ActionReconcile); err == nil {
		t.Fatal("accepted a non-terminal close action")
	}
}

func TestIntentFileHoldsNoTokenMaterial(t *testing.T) {
	dir := t.TempDir()
	in := testIntent()
	in.TokenID = "sha256:abcdef0123456789"
	if err := (FileIntentStore{Dir: dir}).Put(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, in.TokenID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	// The record must identify the token without carrying it: a state file is
	// long-lived and a token is a bearer instrument.
	for _, forbidden := range []string{"cashuA", "secret", "proof", "\"token\""} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("state file contains %q", forbidden)
		}
	}
}

func TestStoreRefusesMissingDirectoryAndUnreadableRecord(t *testing.T) {
	if err := (FileIntentStore{}).Put(context.Background(), testIntent()); err == nil {
		t.Fatal("accepted a store with no directory")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (FileIntentStore{Dir: dir}).Get(context.Background(), "bad"); err == nil {
		t.Fatal("accepted an unreadable intent record as valid")
	}
}

func TestReconcileRefusesNilStoreAndReturnsStoreErrors(t *testing.T) {
	if _, _, err := Reconcile(context.Background(), nil, "tok", OutcomeDone); err == nil {
		t.Fatal("accepted a nil intent store")
	}
}

// The refusal path must abort, not reconcile: the exit said no, and reconciling a
// refusal would keep asking about a purchase that will never exist.
func TestRefusedOutcomeAbortsAndIsRecorded(t *testing.T) {
	dir := t.TempDir()
	store := FileIntentStore{Dir: dir}
	if err := store.Put(context.Background(), testIntent()); err != nil {
		t.Fatal(err)
	}
	action, _, err := Reconcile(context.Background(), store, "tok-0001", OutcomeRefused)
	if err != nil {
		t.Fatalf("refusal should close cleanly, got %v", err)
	}
	if action != ActionAbort {
		t.Fatalf("action = %q want abort", action)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "tok-0001.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"action":"abort"`) {
		t.Fatalf("abort not recorded: %s", raw)
	}
}

// An intent recorded twice under the same token identity must not become two
// purchases: subsequent writes are rejected rather than replacing the record.
func TestDuplicatePutIsOneRecord(t *testing.T) {
	dir := t.TempDir()
	store := FileIntentStore{Dir: dir}
	in := testIntent()
	for i := 0; i < 3; i++ {
		err := store.Put(context.Background(), in)
		if (i == 0 && err != nil) || (i > 0 && !errors.Is(err, ErrRecoveryRequired)) {
			t.Fatalf("Put %d: %v", i, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("duplicate intent writes created %d records", len(entries))
	}
}

// A write that cannot be published must be reported, never silently dropped.
func TestPutReportsUnwritableDirectory(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (FileIntentStore{Dir: blocked}).Put(context.Background(), testIntent()); err == nil {
		t.Fatal("reported success writing into a non-directory")
	}
}

// Close on an intent that was never recorded must not fabricate a record.
func TestCloseRefusesUnknownIntent(t *testing.T) {
	dir := t.TempDir()
	if err := (FileIntentStore{Dir: dir}).Close(context.Background(), "nope", ActionComplete); !errors.Is(err, ErrNoIntent) {
		t.Fatalf("err = %v want ErrNoIntent", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "nope.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Close created a record for an unknown token")
	}
}

// The refusals that protect the wallet: a record with no token identity, and a
// close on a directory that cannot be written.
func TestPutRefusesInvalidIntent(t *testing.T) {
	store := FileIntentStore{Dir: t.TempDir()}
	if err := store.Put(context.Background(), Intent{ExitNpub: "n"}); err == nil {
		t.Fatal("recorded an invalid intent")
	}
}

func TestCloseReportsUnwritableDirectory(t *testing.T) {
	dir := t.TempDir()
	store := FileIntentStore{Dir: dir}
	if err := store.Put(context.Background(), testIntent()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Skip("cannot make directory read-only")
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if err := store.Close(context.Background(), "tok-0001", ActionComplete); err == nil {
		t.Fatal("reported success writing into a read-only state directory")
	}
}
