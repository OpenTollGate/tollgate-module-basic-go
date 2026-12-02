package fipspurchase

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// The package id shape the tool itself writes: `p` and 16 small hex digits.
const goodPackage = `p0123456789abcdef`

// Synthetic custody source for local fixtures only; not a real Cashu token.
func testTokenSource(_ context.Context, _ Intent) (string, error) { return "test-only-token", nil }

type fakeRunner struct {
	calls   int
	codes   []int
	stdouts []string
	stderrs []string
	args    [][]string
	tokens  []string
}

func (f *fakeRunner) Buy(_ context.Context, args []string, token string) (int, string, string, error) {
	i := f.calls
	f.calls++
	f.args = append(f.args, args)
	f.tokens = append(f.tokens, token)
	if i >= len(f.codes) {
		return 3, "", "", nil
	}
	out, errs := "", ""
	if i < len(f.stdouts) {
		out = f.stdouts[i]
	}
	if i < len(f.stderrs) {
		errs = f.stderrs[i]
	}
	return f.codes[i], out, errs, nil
}

func boughtJSON(again bool) string {
	a := "false"
	if again {
		a = "true"
	}
	return `{"paid_sat":500,"fee_sat":1,"again":` + a + `,"added":false,"package":{"id":"` + goodPackage + `"}}`
}

// The reconciliation signal exists in the shipped source: `again` means this
// token bought the package before. If we ever stop reading it, a lost answer
// becomes a second charge.
func TestAgainMeansThisTokenAlreadyBoughtIt(t *testing.T) {
	res, err := ClassifyOutput(0, boughtJSON(true), "")
	if err != nil {
		t.Fatalf("ClassifyOutput: %v", err)
	}
	if !res.AlreadyBought {
		t.Fatal("again:true was not recognised as an already-completed purchase")
	}
	if res.Bought == nil || res.Bought.PaidSat != 500 || res.Bought.FeeSat != 1 {
		t.Fatalf("answer not parsed: %+v", res.Bought)
	}
}

func TestFirstPurchaseIsNotReportedAsAlreadyBought(t *testing.T) {
	res, err := ClassifyOutput(0, boughtJSON(false), "")
	if err != nil {
		t.Fatal(err)
	}
	if res.AlreadyBought {
		t.Fatal("a first purchase was reported as already bought")
	}
}

// Exit 0 with output that is not the documented answer is NOT a purchase. It must
// fall to unknown, which reconciles.
func TestExitZeroWithUnreadableOutputIsUnknownNotDone(t *testing.T) {
	for _, out := range []string{"", "paid: 500 sat arrived", `{"nothing":"here"}`, `{"package":{"id":"nonsense"}}`, `{"key":"zz"}`} {
		res, err := ClassifyOutput(0, out, "")
		if res.Outcome == OutcomeDone {
			t.Fatalf("unreadable output %q classified as done", out)
		}
		if Next(res.Outcome) != ActionReconcile {
			t.Fatalf("unreadable output %q would not reconcile", out)
		}
		if err == nil {
			t.Fatalf("unreadable output %q reported no error", out)
		}
	}
}

func TestUndecidedAndKilledBothReconcile(t *testing.T) {
	for _, code := range []int{3, 137, 255} {
		res, err := ClassifyOutput(code, "", "the same purchase, and is not paid twice")
		if err != nil {
			t.Fatalf("exit %d: %v", code, err)
		}
		if Next(res.Outcome) != ActionReconcile {
			t.Fatalf("exit %d would not reconcile", code)
		}
		if res.Said == "" {
			t.Fatalf("exit %d lost the tool's message", code)
		}
	}
}

func TestRefusalAborts(t *testing.T) {
	res, _ := ClassifyOutput(1, "", "the exit does not take cashu just now")
	if Next(res.Outcome) != ActionAbort {
		t.Fatal("a refusal would reconcile instead of aborting")
	}
	if !strings.Contains(res.Said, "cashu") {
		t.Fatalf("refusal message lost: %q", res.Said)
	}
}

// The ordering property: with no durable intent, nothing is invoked. This is the
// one mistake that genuinely loses money.
func TestExecuteRefusesToInvokeWithoutADurableIntent(t *testing.T) {
	dir := t.TempDir()
	f := &fakeRunner{}
	// A directory path that is actually a file cannot be written to.
	blocked := dir + "/blocked"
	if err := writeFileForTest(blocked); err != nil {
		t.Fatal(err)
	}
	p := Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: blocked}, Runner: f}
	if _, err := p.Execute(context.Background(), testIntent()); err == nil {
		t.Fatal("reported success without a durable intent")
	}
	if f.calls != 0 {
		t.Fatalf("invoked the tool %d time(s) with no recorded intent", f.calls)
	}
}

// The full undecided path: one invocation, then recovery of the same intent, which
// reports again:true because the token had already bought the package. One
// purchase, one package, no second charge.
func TestUndecidedThenRecoveredAsAlreadyBought(t *testing.T) {
	dir := t.TempDir()
	f := &fakeRunner{
		codes:   []int{3, 0},
		stdouts: []string{"", boughtJSON(true)},
		stderrs: []string{"what became of the token is not known yet", ""},
	}
	p := Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f}

	res, err := p.Execute(context.Background(), testIntent())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if Next(res.Outcome) != ActionReconcile {
		t.Fatalf("undecided did not reconcile: %+v", res)
	}

	rec, err := p.Recover(context.Background(), "tok-0001")
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if !rec.AlreadyBought {
		t.Fatal("recovery did not recognise that the token had already bought the package")
	}
	if f.calls != 2 {
		t.Fatalf("invocations = %d; recovery must reuse the same purchase, not start a new one", f.calls)
	}
	// Same exit and package both times: it is the same purchase.
	if f.args[0][1] != f.args[1][1] || f.args[0][2] != f.args[1][2] {
		t.Fatalf("recovery changed the purchase: %v vs %v", f.args[0], f.args[1])
	}
}

// A refusal closes the intent, so a later recovery cannot reopen a purchase that
// will never exist.
func TestRefusalClosesIntent(t *testing.T) {
	dir := t.TempDir()
	f := &fakeRunner{codes: []int{1}, stderrs: []string{"the exit sells no package 9gb"}}
	p := Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f}
	if _, err := p.Execute(context.Background(), testIntent()); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := (FileIntentStore{Dir: dir}).Close(context.Background(), "tok-0001", ActionReconcile); err == nil {
		t.Fatal("a closed intent accepted a non-terminal action after refusal")
	}
}

func TestExecuteReportsToolThatDidNotStart(t *testing.T) {
	p := Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: t.TempDir()}, Runner: failingRunner{}}
	res, err := p.Execute(context.Background(), testIntent())
	if err == nil {
		t.Fatal("a tool that never started was reported as a completed invocation")
	}
	if Next(res.Outcome) == ActionComplete {
		t.Fatal("a tool that never started was treated as a purchase")
	}
}

type failingRunner struct{}

func (failingRunner) Buy(context.Context, []string, string) (int, string, string, error) {
	return 0, "", "", errTestStart
}

func writeFileForTest(path string) error {
	return os.WriteFile(path, []byte("x"), 0o600)
}

var errTestStart = errors.New("exec: not a binary")

// Recover refuses a token whose intent was never recorded: without a record we
// cannot tell whether it was already sent.
func TestRecoverRefusesUnrecordedToken(t *testing.T) {
	f := &fakeRunner{}
	p := Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: t.TempDir()}, Runner: f}
	if _, err := p.Recover(context.Background(), "tok-never"); !errors.Is(err, ErrNoIntent) {
		t.Fatalf("err = %v want ErrNoIntent", err)
	}
	if f.calls != 0 {
		t.Fatal("recovery invoked the tool for a token it has no record of")
	}
}

// A completed purchase closes the intent; recovering afterwards must not invoke
// the tool a second time as if the purchase were still open.
func TestCompletedPurchaseIsRecordedAsTerminal(t *testing.T) {
	dir := t.TempDir()
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	p := Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f}
	res, err := p.Execute(context.Background(), testIntent())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Outcome != OutcomeDone || res.AlreadyBought {
		t.Fatalf("first purchase misclassified: %+v", res)
	}
	if err := (FileIntentStore{Dir: dir}).Close(context.Background(), "tok-0001", ActionReconcile); err == nil {
		t.Fatal("a completed intent accepted a non-terminal action")
	}
}

// A successful purchase must pass the same exit and package on a recovery, never
// a re-derived or edited command.
func TestPurchaseArgumentsComeFromTheIntent(t *testing.T) {
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	p := Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: t.TempDir()}, Runner: f}
	in := testIntent()
	if _, err := p.Execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	args := f.args[0]
	if args[0] != "buy" || args[1] != in.ExitNpub || args[2] != in.Package {
		t.Fatalf("unexpected argv: %v", args)
	}
	// The token is never in argv.
	for _, a := range args {
		if strings.Contains(a, "cashu") {
			t.Fatalf("token material in argv: %v", args)
		}
	}
	if args[len(args)-1] != "--json" {
		t.Fatalf("machine-readable output not requested: %v", args)
	}
}

// The real runner, against a script that is the tool for this test only: it
// proves the exit code reaches the classifier and that a missing binary is not
// mistaken for a purchase.
func TestExecRunnerCarriesExitCodeAndOutput(t *testing.T) {
	dir := t.TempDir()
	script := dir + "/fake-pay"
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho '"+boughtJSON(true)+"'\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, _, err := ExecRunner{Path: script}.Buy(context.Background(), []string{"buy", "npub1e", "1gb"}, "test-only-token")
	if err != nil {
		t.Fatalf("ExecRunner: %v", err)
	}
	if code != 3 {
		t.Fatalf("exit code = %d want 3", code)
	}
	res, _ := ClassifyOutput(code, out, "")
	if Next(res.Outcome) != ActionReconcile {
		t.Fatal("a scripted undecided exit did not reconcile")
	}
}

func TestExecRunnerRefusesEmptyPathAndMissingBinary(t *testing.T) {
	if _, _, _, err := (ExecRunner{}).Buy(context.Background(), nil, "test-only-token"); err == nil {
		t.Fatal("accepted an empty tool path")
	}
	if _, _, _, err := (ExecRunner{Path: "/nonexistent/fips-exit-pay"}).Buy(context.Background(), nil, "test-only-token"); err == nil {
		t.Fatal("a missing binary was reported as a completed invocation")
	}
}

func TestKeyShapeIsChecked(t *testing.T) {
	good := strings.Repeat("ab", 32)
	if !isKeyHex(good) {
		t.Fatal("a 64-hex key was rejected")
	}
	for _, bad := range []string{"", strings.Repeat("a", 63), strings.Repeat("z", 64)} {
		if isKeyHex(bad) {
			t.Fatalf("accepted malformed key %q", bad)
		}
	}
}
