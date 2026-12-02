package fipspurchase

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const bootTerms = `{"version":1,"exit":{"npub":"npub1exit"},"mints":["https://mint.a"],` +
	`"methods":["cashu"],"packages":[{"id":"1gb","bytes":1000000000,"sat":500,"days":30}]}`

type stubSettlement struct {
	settled bool
	err     error
	calls   int
}

func (s *stubSettlement) Settled(context.Context, string, BootstrapRequest, Result) (bool, error) {
	s.calls++
	return s.settled, s.err
}

func bootRequest() BootstrapRequest {
	return BootstrapRequest{
		Terms:       bootTerms,
		ExitNpub:    "npub1exit",
		Package:     "1gb",
		TokenMint:   "https://mint.a",
		RouterMints: []string{"https://mint.a"},
		// A real secret, so settlement can be established from the token itself.
		TokenSecrets: []string{"test-secret-01"},
		Intent:       testIntent(),
	}
}

func credit() Credit {
	return Credit{Customer: "npub1customer", Bytes: 1_000_000_000, Package: "1gb"}
}

func newBootstrapper(t *testing.T, f *fakeRunner, settlement SettlementSource) (Bootstrapper, *MemoryLedger) {
	t.Helper()
	ledger := NewMemoryLedger()
	return Bootstrapper{
		Store:      FileIntentStore{Dir: t.TempDir()},
		Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: t.TempDir()}, Runner: f},
		Settlement: settlement,
		Ledger:     ledger,
	}, ledger
}

// The happy path: one invocation, settlement confirmed, exactly one credit.
func TestBootstrapCreditsOnceAfterSettlement(t *testing.T) {
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	s := &stubSettlement{settled: true}
	dir := t.TempDir()
	b := Bootstrapper{
		Store:      FileIntentStore{Dir: dir},
		Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
		Settlement: s,
		Ledger:     NewMemoryLedger(),
	}
	got, err := b.Run(context.Background(), bootRequest(), credit())
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if got.Customer != "npub1customer" || got.Bytes != 1_000_000_000 {
		t.Fatalf("wrong credit: %+v", got)
	}
	if f.calls != 1 {
		t.Fatalf("invocations = %d want exactly one", f.calls)
	}
	if s.calls != 1 {
		t.Fatalf("settlement checks = %d", s.calls)
	}
	// The token reaches the tool whole: one invocation with one token file, no split.
	args := f.args[0]
	if args[0] != "buy" || args[len(args)-1] != "--json" {
		t.Fatalf("unexpected argv: %v", args)
	}
	if _, done, _ := b.Ledger.(*MemoryLedger).Credited(context.Background(), "tok-0001"); !done {
		t.Fatal("credit was not recorded")
	}
}

// Replay: the same token must not be sent again and must not credit twice.
func TestBootstrapReplayIsRefusedBeforeAnyInvocation(t *testing.T) {
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	s := &stubSettlement{settled: true}
	dir := t.TempDir()
	ledger := NewMemoryLedger()
	b := Bootstrapper{
		Store:      FileIntentStore{Dir: dir},
		Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
		Settlement: s, Ledger: ledger,
	}
	if _, err := b.Run(context.Background(), bootRequest(), credit()); err != nil {
		t.Fatal(err)
	}
	before := f.calls
	_, err := b.Run(context.Background(), bootRequest(), credit())
	if !errors.Is(err, ErrAlreadyBootstrapped) {
		t.Fatalf("err = %v want ErrAlreadyBootstrapped", err)
	}
	if f.calls != before {
		t.Fatal("a replayed bootstrap invoked the tool again")
	}
}

// The settlement rule: the exit said done, but the authority does not confirm it.
// No access, and no credit.
func TestBootstrapGrantsNothingWhenSettlementIsUnproven(t *testing.T) {
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	s := &stubSettlement{settled: false}
	dir := t.TempDir()
	ledger := NewMemoryLedger()
	b := Bootstrapper{
		Store:      FileIntentStore{Dir: dir},
		Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
		Settlement: s, Ledger: ledger,
	}
	_, err := b.Run(context.Background(), bootRequest(), credit())
	if !errors.Is(err, ErrNotSettled) {
		t.Fatalf("err = %v want ErrNotSettled", err)
	}
	if _, done, _ := ledger.Credited(context.Background(), "tok-0001"); done {
		t.Fatal("credited access without settlement")
	}
}

// A settlement source that errors is not a yes.
func TestBootstrapTreatsSettlementErrorAsNoAccess(t *testing.T) {
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	s := &stubSettlement{settled: true, err: errors.New("mint unreachable")}
	dir := t.TempDir()
	b := Bootstrapper{
		Store:      FileIntentStore{Dir: dir},
		Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
		Settlement: s, Ledger: NewMemoryLedger(),
	}
	if _, err := b.Run(context.Background(), bootRequest(), credit()); err == nil {
		t.Fatal("a settlement error granted access")
	}
}

// Incompatible offers must be refused BEFORE the token is forwarded, and nothing
// may be invoked.
func TestBootstrapRefusesIncompatibleOfferBeforeForwarding(t *testing.T) {
	cases := map[string]func(*BootstrapRequest){
		"no shared mint": func(r *BootstrapRequest) { r.RouterMints = []string{"https://mint.other"} },
		"exit does not take cashu": func(r *BootstrapRequest) {
			r.Terms = `{"version":1,"exit":{"npub":"npub1exit"},"mints":["https://mint.a"],` +
				`"methods":["bolt11"],"packages":[{"id":"1gb","bytes":1000000000,"sat":500,"days":30}]}`
		},
		"package not sold": func(r *BootstrapRequest) { r.Package = "9gb" },
		"token mint not accepted": func(r *BootstrapRequest) {
			r.TokenMint = "https://mint.other"
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
			s := &stubSettlement{settled: true}
			dir := t.TempDir()
			b := Bootstrapper{
				Store:      FileIntentStore{Dir: dir},
				Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
				Settlement: s, Ledger: NewMemoryLedger(),
			}
			req := bootRequest()
			mutate(&req)
			_, err := b.Run(context.Background(), req, credit())
			if !errors.Is(err, ErrIncompatibleOffer) {
				t.Fatalf("err = %v want ErrIncompatibleOffer", err)
			}
			if f.calls != 0 {
				t.Fatal("the customer's token was forwarded for an offer that cannot settle")
			}
			if s.calls != 0 {
				t.Fatal("settlement was consulted for an offer that was never forwarded")
			}
		})
	}
}

// An undecided purchase must not credit, and must leave the intent open so a
// recovery can settle it later.
func TestBootstrapDoesNotCreditAnUndecidedPurchase(t *testing.T) {
	f := &fakeRunner{codes: []int{3}, stderrs: []string{"not known yet"}}
	s := &stubSettlement{settled: true}
	dir := t.TempDir()
	ledger := NewMemoryLedger()
	b := Bootstrapper{
		Store:      FileIntentStore{Dir: dir},
		Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
		Settlement: s, Ledger: ledger,
	}
	_, err := b.Run(context.Background(), bootRequest(), credit())
	if !errors.Is(err, ErrNotSettled) {
		t.Fatalf("err = %v want ErrNotSettled", err)
	}
	if _, done, _ := ledger.Credited(context.Background(), "tok-0001"); done {
		t.Fatal("credited an undecided purchase")
	}
	if s.calls != 0 {
		t.Fatal("asked settlement for a purchase that did not complete")
	}
	// The intent survives: reconciliation can still settle it.
	if _, err := (FileIntentStore{Dir: dir}).Get(context.Background(), "tok-0001"); err != nil {
		t.Fatalf("intent lost after an undecided purchase: %v", err)
	}
}

// The zero-float assertion: no funded wallet is consulted anywhere on this path.
// If a wallet ever becomes a requirement, this test's inputs stay sufficient and
// the bootstrap stops working — which is the point of asserting it.
func TestBootstrapNeedsNoFundedWallet(t *testing.T) {
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	s := &stubSettlement{settled: true}
	dir := t.TempDir()
	b := Bootstrapper{
		Store:      FileIntentStore{Dir: dir},
		Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
		Settlement: s, Ledger: NewMemoryLedger(),
	}
	// No balance, no pre-existing package, no float: only the request and the token.
	// The token's own proofs are what settlement is established from, so they are part
	// of "only the token" — not an extra resource.
	req := bootRequest()
	req.TokenSecrets = []string{"test-secret-01"}
	if _, err := b.Run(context.Background(), req, credit()); err != nil {
		t.Fatalf("zero-float bootstrap failed: %v", err)
	}
}

// The binding test: settlement must be established from the request's OWN proof
// secrets. A caller that supplies Y values from some other token would get a true
// answer to the wrong question, so the derivation happens inside Run.
func TestBootstrapDerivesSettlementYFromTheTokensOwnSecrets(t *testing.T) {
	// The cross-vector secret and its known Y: if Run derives properly, the mint is
	// asked about exactly this Y.
	const secret = "test-secret-01"
	const wantY = "0279110ffdbbaccf1f96e0641dd8794fb206e8f95eb52c0fa001487b070cb5f7b1"

	mint := &stubMint{status: 200, body: statesBody(wantY, "SPENT")}
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	dir := t.TempDir()
	ledger := NewMemoryLedger()
	b := Bootstrapper{
		Store:    FileIntentStore{Dir: dir},
		Purchase: Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
		// Synthetic authorization isolates proof derivation, not real receipt authentication.
		Settlement: MintSettlement{Transport: mint, Buyer: "npub1customer", ReceiptVerifier: syntheticReceiptVerifier{authorized: true}},
		Ledger:     ledger,
	}
	req := bootRequest()
	req.TokenSecrets = []string{secret}
	req.TokenYs = nil
	req.Intent.ExitNpub = req.ExitNpub
	req.Intent.MintURL = req.TokenMint

	if _, err := b.Run(context.Background(), req, credit()); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if !strings.Contains(string(mint.gotBody), wantY) {
		t.Fatalf("the mint was not asked about the derived Y: %s", mint.gotBody)
	}
}

// No secrets and no Y values: settlement cannot be established, and access is refused
// rather than assumed.
func TestBootstrapRefusesWhenSettlementCannotBeEstablished(t *testing.T) {
	mint := &stubMint{status: 200, body: statesBody()}
	f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
	dir := t.TempDir()
	b := Bootstrapper{
		Store:      FileIntentStore{Dir: dir},
		Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
		Settlement: MintSettlement{Transport: mint},
		Ledger:     NewMemoryLedger(),
	}
	req := bootRequest()
	req.TokenSecrets = nil
	req.TokenYs = nil
	_, err := b.Run(context.Background(), req, credit())
	if !errors.Is(err, ErrNotSettled) {
		t.Fatalf("err = %v want ErrNotSettled", err)
	}
	if mint.requests != 0 {
		t.Fatal("asked the mint with nothing to ask about")
	}
}
