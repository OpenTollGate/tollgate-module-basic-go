package purchase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func token(s string) []byte {
	return []byte(`{"mint":"https://mint.test","proofs":[{"secret":"` + s + `"}]}`)
}

func newJournal(t *testing.T) Journal {
	t.Helper()
	return Journal{Dir: filepath.Join(t.TempDir(), "journal")}
}

func fixedNow() time.Time { return t0 }

// A settled answer must record the package and the settlement time.
func TestBuySettles(t *testing.T) {
	j := newJournal(t)
	in, err := NewIntent(token("a"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	if err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, Command) (int, []byte, error) {
		return 0, []byte(`{"package":{"id":"pkg-1"},"paid_sat":100,"again":false}`), nil
	}
	res, err := Buy(context.Background(), j, in, token("a"), Command{Path: "fips-exit-pay"}, run, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome.Kind != KindSettled || res.Outcome.Package != "pkg-1" {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	if res.Intent.State != StateSettled || res.Intent.SettledAt == nil {
		t.Fatalf("intent = %+v", res.Intent)
	}
	if ok, why, _ := MaySell(j); !ok {
		t.Fatalf("settled purchase blocks selling: %s", why)
	}
}

// The core rule: a hard timeout is unknown, and must lead to reconciliation.
// It must never be recorded as a refund-able failure that invites a resend.
func TestTimeoutLeadsToReconcileNotResend(t *testing.T) {
	j := newJournal(t)
	in, _ := NewIntent(token("b"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	calls := 0
	run := func(context.Context, Command) (int, []byte, error) {
		calls++
		return -1, nil, ErrTimedOut
	}
	res, err := Buy(context.Background(), j, in, token("b"), Command{Path: "x"}, run, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Fatal("timeout not recorded")
	}
	if res.Intent.State != StateReconcile {
		t.Fatalf("state = %q, want reconcile", res.Intent.State)
	}
	// Selling must be blocked while the outcome is unknown.
	if ok, why, _ := MaySell(j); ok {
		t.Fatal("sold while a purchase outcome was unknown")
	} else if why != "purchase-outcome-unknown" {
		t.Fatalf("block reason = %q", why)
	}
	// And a second attempt with the same token must refuse before running.
	_, err = Buy(context.Background(), j, in, token("b"), Command{Path: "x"}, run, fixedNow)
	if !errors.Is(err, ErrWouldDoubleSpend) {
		t.Fatalf("second attempt allowed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("tool invoked %d times for one intent", calls)
	}
}

// A waiting answer is not a failure either: the exit has the token.
func TestWaitingIsNotFailure(t *testing.T) {
	j := newJournal(t)
	in, _ := NewIntent(token("c"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	for _, code := range []string{"not-yet", "try-again", "under-way"} {
		run := func(context.Context, Command) (int, []byte, error) {
			return 3, []byte(`{"code":"` + code + `"}`), nil
		}
		dir := newJournal(t)
		res, err := Buy(context.Background(), dir, in, token("c"), Command{Path: "x"}, run, fixedNow)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome.Kind != KindWaiting {
			t.Fatalf("%s read as %q", code, res.Outcome.Kind)
		}
		if res.Intent.State != StateReconcile {
			t.Fatalf("%s left state %q", code, res.Intent.State)
		}
	}
	_ = j
}

func TestRefusedIsTerminalAndSpendsNothing(t *testing.T) {
	j := newJournal(t)
	in, _ := NewIntent(token("d"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	run := func(context.Context, Command) (int, []byte, error) {
		return 1, []byte(`{"code":"the exit does not take this mint"}`), nil
	}
	res, err := Buy(context.Background(), j, in, token("d"), Command{Path: "x"}, run, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome.Kind != KindRefused || res.Intent.State != StateRefused {
		t.Fatalf("refused not terminal: %+v", res)
	}
	// A refusal does not block selling: nothing was spent.
	if ok, _, _ := MaySell(j); !ok {
		t.Fatal("a refusal blocked selling")
	}
}

// A crash between the durable write and the tool call must leave a record
// that blocks a blind retry.
func TestCrashAfterIntentBlocksRetry(t *testing.T) {
	j := newJournal(t)
	in, _ := NewIntent(token("e"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	if err := j.Create(in); err != nil {
		t.Fatal(err)
	}
	// Simulate the process dying here. A new process starts and tries again.
	exists, settled, err := j.Check(token("e"))
	if err != nil {
		t.Fatal(err)
	}
	if !exists || settled {
		t.Fatalf("record after crash: exists=%v settled=%v", exists, settled)
	}
	if ok, _, _ := MaySell(j); ok {
		t.Fatal("unknown-outcome record did not block selling")
	}
}

// Replaying the same token after a settlement must report the existing
// purchase, not buy a second package.
func TestReplayAfterSettlementDoesNotRebuy(t *testing.T) {
	j := newJournal(t)
	in, _ := NewIntent(token("f"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	settle := func(context.Context, Command) (int, []byte, error) {
		return 0, []byte(`{"package":{"id":"pkg-1"},"paid_sat":100}`), nil
	}
	if _, err := Buy(context.Background(), j, in, token("f"), Command{Path: "x"}, settle, fixedNow); err != nil {
		t.Fatal(err)
	}
	calls := 0
	again := func(context.Context, Command) (int, []byte, error) {
		calls++
		return 0, []byte(`{"package":{"id":"pkg-2"}}`), nil
	}
	res, err := Buy(context.Background(), j, in, token("f"), Command{Path: "x"}, again, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("tool invoked %d times on replay", calls)
	}
	if res.Outcome.Kind != KindAlreadyBought {
		t.Fatalf("replay read as %q", res.Outcome.Kind)
	}
}

// The token's own bytes must never be written to the journal.
func TestJournalNeverStoresTheToken(t *testing.T) {
	j := newJournal(t)
	tok := token("SUPERSECRETSECRET")
	in, _ := NewIntent(tok, "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	run := func(context.Context, Command) (int, []byte, error) {
		return -1, nil, ErrTimedOut
	}
	if _, err := Buy(context.Background(), j, in, tok, Command{Path: "x"}, run, fixedNow); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(j.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(j.Dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if contains(string(b), "SUPERSECRETSECRET") {
			t.Fatalf("token material written to journal file %s", e.Name())
		}
	}
}

func contains(h, n string) bool {
	return len(n) > 0 && len(h) >= len(n) && (func() bool {
		for i := 0; i+len(n) <= len(h); i++ {
			if h[i:i+len(n)] == n {
				return true
			}
		}
		return false
	})()
}

// Exit 0 without a package is a usage-shaped answer, not a sale.
func TestExitZeroWithoutPackageIsNotSettled(t *testing.T) {
	o := Interpret(0, []byte(`{"code":"something"}`))
	if o.Kind != KindAmbiguous {
		t.Fatalf("bare exit 0 read as %q", o.Kind)
	}
}

// A body claiming success must not override a failing exit code.
func TestBodyCannotClaimSuccessAgainstExitCode(t *testing.T) {
	o := Interpret(1, []byte(`{"package":{"id":"pkg-1"},"paid_sat":100}`))
	if o.Kind == KindSettled || o.Kind == KindAlreadyBought {
		t.Fatalf("failed exit with a success-shaped body read as %q", o.Kind)
	}
}

func TestInterpretWaitingNeedsNonZeroExit(t *testing.T) {
	if o := Interpret(0, []byte(`{"code":"under-way"}`)); o.Kind != KindAmbiguous {
		t.Fatalf("waiting code with exit 0 read as %q", o.Kind)
	}
	if o := Interpret(3, []byte(`{"code":"under-way"}`)); o.Kind != KindWaiting {
		t.Fatalf("waiting code with exit 3 read as %q", o.Kind)
	}
}

func TestAlreadyBoughtFlag(t *testing.T) {
	o := Interpret(0, []byte(`{"package":{"id":"pkg-1"},"paid_sat":100,"again":true}`))
	if o.Kind != KindAlreadyBought {
		t.Fatalf("again=true read as %q", o.Kind)
	}
}

func TestNewIntentRejectsEmptyToken(t *testing.T) {
	if _, err := NewIntent(nil, "npub1exit", "1h", "https://mint.test", "sat", 100, t0); err == nil {
		t.Fatal("empty token accepted")
	}
	if _, err := NewIntent(token("g"), "npub1exit", "1h", "https://mint.test", "sat", -1, t0); err == nil {
		t.Fatal("negative price accepted")
	}
}

// Two processes racing the same token: exactly one intent may be created.
func TestJournalCreateIsExclusive(t *testing.T) {
	j := newJournal(t)
	in, _ := NewIntent(token("h"), "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
	if err := j.Create(in); err != nil {
		t.Fatal(err)
	}
	if err := j.Create(in); !errors.Is(err, ErrWouldDoubleSpend) {
		t.Fatalf("second create allowed: %v", err)
	}
}

// An unreadable record must block, not vanish.
func TestPendingIncludesCorruptRecord(t *testing.T) {
	j := newJournal(t)
	if err := os.MkdirAll(j.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(j.Dir, "intent-deadbeefdeadbeef.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	pending, err := j.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].State != StateUnknown {
		t.Fatalf("corrupt record not surfaced: %+v", pending)
	}
	if ok, _, _ := MaySell(j); ok {
		t.Fatal("corrupt record did not block selling")
	}
}
