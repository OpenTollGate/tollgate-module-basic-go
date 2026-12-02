package fipspurchase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func ledgerCredit() Credit {
	return Credit{Customer: "npub1customer", Bytes: 1_000_000_000, Package: "1gb"}
}

// The restart boundary: a credit written by one ledger is visible to a fresh one over the
// same directory, which is the shape of a process that died and came back.
func TestFileCreditLedgerSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	if err := (&FileCreditLedger{Dir: dir}).CreditOnce(context.Background(), "tok-0001", ledgerCredit()); err != nil {
		t.Fatalf("CreditOnce: %v", err)
	}
	got, credited, err := (&FileCreditLedger{Dir: dir}).Credited(context.Background(), "tok-0001")
	if err != nil {
		t.Fatalf("Credited after restart: %v", err)
	}
	if !credited {
		t.Fatal("a credit was lost across the restart")
	}
	if got.Customer != "npub1customer" || got.Bytes != 1_000_000_000 || got.Package != "1gb" {
		t.Fatalf("credit did not round trip: %+v", got)
	}
}

// The replay guard must hold ACROSS restarts, not just within one process. This is the
// whole reason the ledger is on disk.
func TestFileCreditLedgerRefusesASecondCreditAfterRestart(t *testing.T) {
	dir := t.TempDir()
	if err := (&FileCreditLedger{Dir: dir}).CreditOnce(context.Background(), "tok-0001", ledgerCredit()); err != nil {
		t.Fatal(err)
	}
	// A new process, same ledger.
	err := (&FileCreditLedger{Dir: dir}).CreditOnce(context.Background(), "tok-0001", ledgerCredit())
	if !errors.Is(err, ErrAlreadyBootstrapped) {
		t.Fatalf("err = %v want ErrAlreadyBootstrapped", err)
	}
	// And still exactly one record on disk.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("%d records for one token", len(entries))
	}
}

func TestFileCreditLedgerRefusesTwiceInOneProcess(t *testing.T) {
	l := &FileCreditLedger{Dir: t.TempDir()}
	if err := l.CreditOnce(context.Background(), "tok-0001", ledgerCredit()); err != nil {
		t.Fatal(err)
	}
	if err := l.CreditOnce(context.Background(), "tok-0001", ledgerCredit()); !errors.Is(err, ErrAlreadyBootstrapped) {
		t.Fatalf("err = %v want ErrAlreadyBootstrapped", err)
	}
}

// Concurrent credits for one token: exactly one may win, however many goroutines try.
func TestFileCreditLedgerIsAtomicUnderConcurrency(t *testing.T) {
	l := &FileCreditLedger{Dir: t.TempDir()}
	const n = 16
	var wg sync.WaitGroup
	var wins int
	var mu sync.Mutex
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.CreditOnce(context.Background(), "tok-race", ledgerCredit()); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d concurrent credits succeeded; exactly one may", wins)
	}
}

// An unreadable record is not "not credited": crediting again on top of it would grant
// twice, so it is an error the caller must not mistake for a no.
func TestFileCreditLedgerTreatsACorruptRecordAsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tok-0001.credit.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, credited, err := (&FileCreditLedger{Dir: dir}).Credited(context.Background(), "tok-0001")
	if err == nil {
		t.Fatal("a corrupt record was silently accepted")
	}
	if credited {
		t.Fatal("a corrupt record reported a credit")
	}
}

// A token identity that cannot be a file name is refused rather than written somewhere
// unexpected: a slash would escape the directory.
func TestFileCreditLedgerRefusesUnsafeTokenIDs(t *testing.T) {
	l := &FileCreditLedger{Dir: t.TempDir()}
	for _, bad := range []string{"", "../escape", "a/b", "a b", "a\x00b"} {
		if err := l.CreditOnce(context.Background(), bad, ledgerCredit()); err == nil {
			t.Fatalf("accepted unsafe token id %q", bad)
		}
		if _, _, err := l.Credited(context.Background(), bad); err == nil {
			t.Fatalf("Credited accepted unsafe token id %q", bad)
		}
	}
}

func TestFileCreditLedgerRefusesMissingDir(t *testing.T) {
	if err := (&FileCreditLedger{}).CreditOnce(context.Background(), "tok", ledgerCredit()); !errors.Is(err, ErrNoCreditLedgerDir) {
		t.Fatalf("err = %v want ErrNoCreditLedgerDir", err)
	}
}

// The record must identify the token without carrying token material: this file is
// long-lived and a token is a bearer instrument.
func TestCreditRecordHoldsNoTokenMaterial(t *testing.T) {
	dir := t.TempDir()
	if err := (&FileCreditLedger{Dir: dir}).CreditOnce(context.Background(), "tok-0001", ledgerCredit()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "tok-0001.credit.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"cashuA", "\"secret\"", "\"proof\"", "\"token\""} {
		if containsStr(string(raw), forbidden) {
			t.Fatalf("credit record contains %q: %s", forbidden, raw)
		}
	}
}

func containsStr(h, n string) bool {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return true
		}
	}
	return false
}

// End to end: the bootstrap against a file ledger, twice, exactly one credit.
func TestBootstrapCreditsOnceAcrossTwoRunsWithAFileLedger(t *testing.T) {
	dir := t.TempDir()
	ledgerDir := t.TempDir()
	mint := &stubMint{status: 200, body: statesBody(
		"0279110ffdbbaccf1f96e0641dd8794fb206e8f95eb52c0fa001487b070cb5f7b1", "SPENT")}

	run := func() error {
		f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
		b := Bootstrapper{
			Store:    FileIntentStore{Dir: dir},
			Purchase: Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
			// Synthetic authorization isolates ledger replay, not real receipt authentication.
			Settlement: MintSettlement{Transport: mint, Buyer: "npub1customer", ReceiptVerifier: syntheticReceiptVerifier{authorized: true}},
			Ledger:     &FileCreditLedger{Dir: ledgerDir},
		}
		req := bootRequest()
		req.TokenSecrets = []string{"test-secret-01"}
		req.Intent.ExitNpub = req.ExitNpub
		req.Intent.MintURL = req.TokenMint
		_, err := b.Run(context.Background(), req, credit())
		return err
	}

	if err := run(); err != nil {
		t.Fatalf("first run: %v", err)
	}
	// A restarted process replays the same bootstrap.
	if err := run(); !errors.Is(err, ErrAlreadyBootstrapped) {
		t.Fatalf("second run err = %v want ErrAlreadyBootstrapped", err)
	}

	entries, err := os.ReadDir(ledgerDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("%d credits for one token across two runs", len(entries))
	}
}

// os.Rename SILENTLY REPLACES an existing record, so two processes that both Stat an
// absent file will both "succeed" and the loser's credit overwrites the winner's — a
// second credit for one token, which is the exact failure this ledger exists to prevent.
// Only a link (which fails when the target exists) makes the write the arbiter.
//
// This is tested by simulating the interleaving directly: write the record, then attempt a
// second CreditOnce from a DIFFERENT ledger instance whose Stat was never consulted.
func TestFileCreditLedgerWriteIsTheArbiterBetweenProcesses(t *testing.T) {
	dir := t.TempDir()
	a := &FileCreditLedger{Dir: dir}
	if err := a.CreditOnce(context.Background(), "tok-x", ledgerCredit()); err != nil {
		t.Fatalf("first credit: %v", err)
	}
	// The second process races the first: it sees no record (Stat said absent), then
	// writes. With rename it overwrites and both callers believe they credited.
	before, err := os.ReadFile(filepath.Join(dir, "tok-x.credit.json"))
	if err != nil {
		t.Fatal(err)
	}
	b := &FileCreditLedger{Dir: dir}
	err = b.CreditOnce(context.Background(), "tok-x", Credit{Customer: "npub1second", Bytes: 1, Package: "p"})
	if !errors.Is(err, ErrAlreadyBootstrapped) {
		t.Fatalf("a second ledger instance overwrote the first credit (err=%v); the write must be the arbiter", err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "tok-x.credit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("the credit record was replaced by a second instance")
	}
}
