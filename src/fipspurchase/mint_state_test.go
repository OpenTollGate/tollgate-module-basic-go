package fipspurchase

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type stubMint struct {
	status   int
	body     string
	err      error
	gotBody  []byte
	gotMint  string
	requests int
}

func (s *stubMint) PostCheckState(_ context.Context, mintURL string, body []byte) (int, []byte, error) {
	s.requests++
	s.gotMint = mintURL
	s.gotBody = body
	return s.status, []byte(s.body), s.err
}

func statesBody(pairs ...string) string {
	var b strings.Builder
	b.WriteString(`{"states":[`)
	for i := 0; i+1 < len(pairs); i += 2 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"Y":"` + pairs[i] + `","state":"` + pairs[i+1] + `"}`)
	}
	b.WriteString(`]}`)
	return b.String()
}

const (
	yA = "02aaaa"
	yB = "02bbbb"
)

// The happy path: every asked-for proof is spent, so the money moved.
func TestAllSpentMeansSettled(t *testing.T) {
	m := &stubMint{status: 200, body: statesBody(yA, "SPENT", yB, "SPENT")}
	spent, why, err := VerifySpent(context.Background(), m, "https://mint.example", []string{yA, yB})
	if err != nil {
		t.Fatalf("VerifySpent: %v", err)
	}
	if !spent {
		t.Fatalf("all-spent answer not settled: %s", why)
	}
	if m.gotMint != "https://mint.example" {
		t.Fatalf("asked the wrong mint: %q", m.gotMint)
	}
	// The request is the NUT-07 body, not something invented.
	if !strings.Contains(string(m.gotBody), `"Ys"`) {
		t.Fatalf("request body is not NUT-07: %s", m.gotBody)
	}
}

// One unspent proof means the exit did not redeem. That is a definite answer, not an
// error, and access must not be granted.
func TestOneUnspentIsNotSettled(t *testing.T) {
	m := &stubMint{status: 200, body: statesBody(yA, "SPENT", yB, "UNSPENT")}
	spent, why, err := VerifySpent(context.Background(), m, "https://mint.example", []string{yA, yB})
	if err != nil {
		t.Fatalf("an unspent proof must not be an error: %v", err)
	}
	if spent {
		t.Fatal("treated a partly-unspent token as settled")
	}
	if !strings.Contains(why, "unspent") {
		t.Fatalf("reason does not say why: %q", why)
	}
}

// PENDING is neither: settlement is undecided, and undecided is not permission.
func TestPendingIsNotSettled(t *testing.T) {
	m := &stubMint{status: 200, body: statesBody(yA, "SPENT", yB, "PENDING")}
	spent, why, _ := VerifySpent(context.Background(), m, "https://mint.example", []string{yA, yB})
	if spent {
		t.Fatal("treated a pending proof as settled")
	}
	if !strings.Contains(why, "pending") {
		t.Fatalf("reason does not say why: %q", why)
	}
}

// #834's first shape: an answer about a Y nobody asked about. Counting it would let a
// mint pad a short reply with states we never requested.
func TestAnswerAboutAForeignProofIsRejected(t *testing.T) {
	m := &stubMint{status: 200, body: statesBody(yA, "SPENT", "02cccc", "SPENT")}
	spent, _, err := VerifySpent(context.Background(), m, "https://mint.example", []string{yA, yB})
	if spent {
		t.Fatal("accepted an answer about a proof that was not asked about")
	}
	if !errors.Is(err, ErrMintAnswer) {
		t.Fatalf("err = %v want ErrMintAnswer", err)
	}
}

// #834's second shape: the same Y twice, to pad a short reply.
func TestDuplicateAnswerIsRejected(t *testing.T) {
	m := &stubMint{status: 200, body: statesBody(yA, "SPENT", yA, "SPENT", yB, "SPENT")}
	spent, _, err := VerifySpent(context.Background(), m, "https://mint.example", []string{yA, yB})
	if spent {
		t.Fatal("accepted a padded answer")
	}
	if !errors.Is(err, ErrMintAnswer) {
		t.Fatalf("err = %v want ErrMintAnswer", err)
	}
}

// A short reply must not be read as "everything I did not hear about is fine".
func TestMissingAnswerIsNotSettled(t *testing.T) {
	m := &stubMint{status: 200, body: statesBody(yA, "SPENT")}
	spent, why, _ := VerifySpent(context.Background(), m, "https://mint.example", []string{yA, yB})
	if spent {
		t.Fatal("treated an incomplete answer as settled")
	}
	if why == "" {
		t.Fatal("no reason given for an incomplete answer")
	}
}

func TestUnknownStateAndNonOKStatusAreNotSettled(t *testing.T) {
	for name, m := range map[string]*stubMint{
		"unknown state": {status: 200, body: statesBody(yA, "BANANA")},
		"http 500":      {status: 500, body: `{}`},
		"http 429":      {status: 429, body: `{}`},
		"not json":      {status: 200, body: `not json`},
	} {
		t.Run(name, func(t *testing.T) {
			spent, _, err := VerifySpent(context.Background(), m, "https://mint.example", []string{yA})
			if spent {
				t.Fatal("treated an unusable answer as settled")
			}
			if err == nil && name != "http 500" && name != "http 429" {
				// Unreadable and unknown-state answers are contract violations, not
				// verdicts; the caller needs to know which.
				if name == "unknown state" || name == "not json" {
					t.Fatalf("%s produced no error", name)
				}
			}
		})
	}
}

func TestTransportErrorIsReported(t *testing.T) {
	m := &stubMint{err: errors.New("mint unreachable")}
	spent, _, err := VerifySpent(context.Background(), m, "https://mint.example", []string{yA})
	if spent {
		t.Fatal("unreachable mint treated as settled")
	}
	if err == nil {
		t.Fatal("unreachable mint produced no error")
	}
}

func TestVerifySpentRefusesEmptyInputs(t *testing.T) {
	m := &stubMint{status: 200, body: statesBody()}
	if _, _, err := VerifySpent(context.Background(), nil, "https://m", []string{yA}); err == nil {
		t.Fatal("accepted a nil transport")
	}
	if _, _, err := VerifySpent(context.Background(), m, "", []string{yA}); err == nil {
		t.Fatal("accepted an empty mint url")
	}
	if _, _, err := VerifySpent(context.Background(), m, "https://m", nil); !errors.Is(err, ErrNoProofs) {
		t.Fatalf("err = %v want ErrNoProofs", err)
	}
	if _, _, err := VerifySpent(context.Background(), m, "https://m", []string{yA, yA}); err == nil {
		t.Fatal("accepted a request that asks about the same Y twice")
	}
	if _, _, err := VerifySpent(context.Background(), m, "https://m", []string{""}); err == nil {
		t.Fatal("accepted an empty Y")
	}
}

// The settlement source must be usable by the bootstrap, and must refuse when the
// caller did not derive the proof values — settlement then cannot be established.
func TestMintSettlementRequiresDerivedProofs(t *testing.T) {
	m := &stubMint{status: 200, body: statesBody(yA, "SPENT")}
	s := MintSettlement{Transport: m, Buyer: "npub1customer", ReceiptVerifier: syntheticReceiptVerifier{authorized: true}}

	req := bootRequest()
	req.TokenYs = nil
	if _, err := s.Settled(context.Background(), "npub1exit", req, Result{}); err == nil {
		t.Fatal("settled with no derived proofs")
	}
	if m.requests != 0 {
		t.Fatal("asked the mint without any proofs to ask about")
	}

	req.TokenYs = []string{yA}
	req.Intent.ExitNpub, req.Intent.MintURL = req.ExitNpub, req.TokenMint
	ok, err := s.Settled(context.Background(), "npub1exit", req, Result{})
	if err != nil {
		t.Fatalf("Settled: %v", err)
	}
	if !ok {
		t.Fatal("a spent proof was not settled")
	}
	if m.requests != 1 {
		t.Fatalf("mint requests = %d", m.requests)
	}
}

func TestMintSettlementNeedsExitAndMint(t *testing.T) {
	s := MintSettlement{Transport: &stubMint{status: 200, body: statesBody()}}
	req := bootRequest()
	req.TokenYs = []string{yA}
	if _, err := s.Settled(context.Background(), "", req, Result{}); err == nil {
		t.Fatal("accepted an empty exit")
	}
	req.TokenMint = ""
	if _, err := s.Settled(context.Background(), "npub1exit", req, Result{}); err == nil {
		t.Fatal("accepted an empty mint")
	}
}

// End to end through the bootstrap: a spent token grants exactly one credit, an
// unspent one grants nothing.
func TestBootstrapGrantsOnlyOnMintSettlement(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		want  bool
	}{
		{"spent", "SPENT", true},
		{"unspent", "UNSPENT", false},
		{"pending", "PENDING", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mint := &stubMint{status: 200, body: statesBody(yA, tc.state)}
			f := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(false)}}
			dir := t.TempDir()
			ledger := NewMemoryLedger()
			b := Bootstrapper{
				Store:      FileIntentStore{Dir: dir},
				Purchase:   Purchase{TokenSource: testTokenSource, Store: FileIntentStore{Dir: dir}, Runner: f},
				Settlement: MintSettlement{Transport: mint, Buyer: "npub1customer", ReceiptVerifier: syntheticReceiptVerifier{authorized: true}},
				Ledger:     ledger,
			}
			req := bootRequest()
			req.Intent.ExitNpub, req.Intent.MintURL = req.ExitNpub, req.TokenMint
			req.TokenYs = []string{yA}
			_, err := b.Run(context.Background(), req, credit())
			if tc.want && err != nil {
				t.Fatalf("spent token did not settle: %v", err)
			}
			if !tc.want && !errors.Is(err, ErrNotSettled) {
				t.Fatalf("err = %v want ErrNotSettled", err)
			}
			_, credited, _ := ledger.Credited(context.Background(), req.Intent.TokenID)
			if credited != tc.want {
				t.Fatalf("credited = %v want %v", credited, tc.want)
			}
		})
	}
}

// The real transport, against a local HTTP server: the URL it builds, the body it
// sends, and the bound on the response it reads.
func TestHTTPMintTransportTalksNUT07(t *testing.T) {
	var gotPath, gotBody, gotCT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotCT = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		_, _ = w.Write([]byte(statesBody(yA, "SPENT")))
	}))
	defer srv.Close()

	tr := HTTPMintTransport{Timeout: 3 * time.Second}
	status, body, err := tr.PostCheckState(context.Background(), srv.URL+"/", []byte(`{"Ys":["`+yA+`"]}`))
	if err != nil {
		t.Fatalf("PostCheckState: %v", err)
	}
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	if gotPath != "/v1/checkstate" {
		t.Fatalf("path = %q want /v1/checkstate (and a trailing slash must not double it)", gotPath)
	}
	if gotCT != "application/json" {
		t.Fatalf("content-type = %q", gotCT)
	}
	if !strings.Contains(gotBody, yA) {
		t.Fatalf("body did not carry the Y: %s", gotBody)
	}
	if !strings.Contains(string(body), "SPENT") {
		t.Fatalf("body = %s", body)
	}
}

// A mint that never answers must not hold a purchase open.
func TestHTTPMintTransportHonoursItsTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	defer func() { close(block); srv.Close() }()

	tr := HTTPMintTransport{Timeout: 150 * time.Millisecond}
	start := time.Now()
	_, _, err := tr.PostCheckState(context.Background(), srv.URL, []byte(`{"Ys":[]}`))
	if err == nil {
		t.Fatal("a hanging mint produced no error")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("timeout did not hold: %v", elapsed)
	}
}

// The whole path through the real transport: VerifySpent against a served mint.
func TestVerifySpentOverHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(statesBody(yA, "SPENT", yB, "SPENT")))
	}))
	defer srv.Close()
	spent, why, err := VerifySpent(context.Background(), HTTPMintTransport{Timeout: 3 * time.Second}, srv.URL, []string{yA, yB})
	if err != nil {
		t.Fatalf("VerifySpent: %v", err)
	}
	if !spent {
		t.Fatalf("not settled: %s", why)
	}
}

// SPENT can result from another party redeeming the token; even again=true
// is not an authenticated receipt for this purchase.
func TestBootstrapSpentWithoutReceiptDoesNotCredit(t *testing.T) {
	for _, again := range []bool{false, true} {
		mint := &stubMint{status: 200, body: statesBody(yA, "SPENT")}
		runner := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(again)}}
		b, ledger := newBootstrapper(t, runner, MintSettlement{Transport: mint})
		req := bootRequest()
		req.TokenYs = []string{yA}
		_, err := b.Run(context.Background(), req, credit())
		if err == nil {
			t.Error("SPENT alone authorized purchase")
		}
		_, credited, _ := ledger.Credited(context.Background(), req.Intent.TokenID)
		if credited {
			t.Errorf("credited without authenticated receipt (again=%v)", again)
		}
	}
}

// Synthetic authorization only: this is NOT signature/receipt verification.
type syntheticReceiptVerifier struct {
	authorized bool
	err        error
}

func (v syntheticReceiptVerifier) VerifyPurchase(_ context.Context, buyer string, req BootstrapRequest, _ Result) (bool, error) {
	if buyer != "npub1customer" || req.Intent.TokenID != "tok-0001" {
		return false, nil
	}
	return v.authorized, v.err
}

func TestBootstrapReceiptAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name     string
		verifier syntheticReceiptVerifier
		want     bool
	}{
		{"reject", syntheticReceiptVerifier{}, false},
		{"error", syntheticReceiptVerifier{authorized: true, err: errors.New("receipt unavailable")}, false},
		{"synthetic authorization", syntheticReceiptVerifier{authorized: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mint := &stubMint{status: 200, body: statesBody(yA, "SPENT")}
			runner := &fakeRunner{codes: []int{0}, stdouts: []string{boughtJSON(true)}}
			b, ledger := newBootstrapper(t, runner, MintSettlement{Transport: mint, Buyer: "npub1customer", ReceiptVerifier: tc.verifier})
			req := bootRequest()
			req.Intent.ExitNpub, req.Intent.MintURL = req.ExitNpub, req.TokenMint
			req.TokenYs = []string{yA}
			_, err := b.Run(context.Background(), req, credit())
			if (err == nil) != tc.want {
				t.Fatalf("err=%v, want credit=%v", err, tc.want)
			}
			_, credited, _ := ledger.Credited(context.Background(), req.Intent.TokenID)
			if credited != tc.want {
				t.Fatalf("credited=%v want=%v", credited, tc.want)
			}
		})
	}
}

func TestMintSettlementRejectsUnboundPurchase(t *testing.T) {
	for _, field := range []string{"exit", "selected exit", "package", "mint", "token", "buyer", "missing buyer"} {
		t.Run(field, func(t *testing.T) {
			req := bootRequest()
			req.Intent.ExitNpub, req.Intent.MintURL = req.ExitNpub, req.TokenMint
			req.TokenYs = []string{yA}
			s := MintSettlement{Transport: &stubMint{status: 200, body: statesBody(yA, "SPENT")}, Buyer: "npub1customer", ReceiptVerifier: syntheticReceiptVerifier{authorized: true}}
			switch field {
			case "exit":
				req.Intent.ExitNpub = "other"
			case "selected exit":
				req.ExitNpub = "other"
			case "package":
				req.Intent.Package = "other"
			case "mint":
				req.Intent.MintURL = "other"
			case "token":
				req.Intent.TokenID = ""
			case "buyer":
				s.Buyer = "other"
			case "missing buyer":
				s.Buyer = ""
			}
			ok, _ := s.Settled(context.Background(), "npub1exit", req, Result{})
			if ok {
				t.Fatal("unbound purchase authorized")
			}
		})
	}
}
