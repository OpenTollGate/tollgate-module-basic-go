package mptcp_bonding

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func paidPeer(paymentURL string) Peer {
	return Peer{
		ID:              "paid",
		Endpoint:        "127.0.0.1:65101",
		Method:          DefaultMethod,
		Mint:            "https://mint.test",
		Metric:          "bytes",
		PricePerStep:    2,
		StepSize:        1 << 20,
		PaymentEndpoint: paymentURL,
	}
}

func TestPayerBuysAndCaches(t *testing.T) {
	var tokenCalls atomic.Int64
	var gotAmount uint64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != "tok-1" {
			t.Errorf("server got token %q", body)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"allotment":1048576,"metric":"bytes","credential":"eph-1","expires_at":%q}`,
			time.Now().Add(time.Hour).Format(time.RFC3339))
	}))
	defer srv.Close()

	payer := &SessionCredentialSource{
		CreateToken: func(_ context.Context, mint string, amount uint64) (string, error) {
			tokenCalls.Add(1)
			gotAmount = amount
			if mint != "https://mint.test" {
				t.Errorf("mint = %q", mint)
			}
			return "tok-1", nil
		},
		Now: func() time.Time { return time.Now() },
	}
	cred, err := payer.Credential(context.Background(), paidPeer(srv.URL))
	if err != nil {
		t.Fatalf("Credential: %v", err)
	}
	if cred != "eph-1" {
		t.Fatalf("credential = %q", cred)
	}
	if gotAmount != 2 {
		t.Fatalf("amount = %d, want 2", gotAmount)
	}
	if _, err := payer.Credential(context.Background(), paidPeer(srv.URL)); err != nil {
		t.Fatalf("cached Credential: %v", err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("cached session bought again: %d", tokenCalls.Load())
	}
	sessions := payer.Sessions()
	if len(sessions) != 1 || sessions[0].Spent != 2 || sessions[0].Allotment != 1048576 {
		t.Fatalf("sessions = %+v", sessions)
	}
}

func TestPayerRenewsNearExpiry(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		exp := time.Now().Add(30 * time.Second) // inside the 60s refresh margin
		fmt.Fprintf(w, `{"allotment":1048576,"metric":"bytes","credential":"eph-%d","expires_at":%q}`,
			n, exp.Format(time.RFC3339))
	}))
	defer srv.Close()

	payer := &SessionCredentialSource{
		CreateToken: func(context.Context, string, uint64) (string, error) { return "tok", nil },
	}
	first, err := payer.Credential(context.Background(), paidPeer(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	second, err := payer.Credential(context.Background(), paidPeer(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("near-expiry session was not renewed: %q == %q", first, second)
	}
	if calls.Load() != 2 {
		t.Fatalf("payment calls = %d, want 2", calls.Load())
	}
}

func TestPayerHTTPErrorRecovers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer srv.Close()

	var recovered string
	payer := &SessionCredentialSource{
		CreateToken: func(context.Context, string, uint64) (string, error) { return "tok-err", nil },
		RecoverToken: func(token, mint string, cause error) {
			recovered = token
		},
	}
	if _, err := payer.Credential(context.Background(), paidPeer(srv.URL)); err == nil {
		t.Fatal("expected an error")
	}
	if recovered != "tok-err" {
		t.Fatalf("recovery got %q", recovered)
	}
	if len(payer.Sessions()) != 0 {
		t.Fatal("failed session was cached")
	}
}

func TestPayerMissingCredentialIsAmbiguousAndNotRecovered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"allotment":1,"metric":"bytes"}`)
	}))
	defer srv.Close()

	recovered := false
	payer := &SessionCredentialSource{
		CreateToken:  func(context.Context, string, uint64) (string, error) { return "tok", nil },
		RecoverToken: func(string, string, error) { recovered = true },
	}
	if _, err := payer.Credential(context.Background(), paidPeer(srv.URL)); err == nil {
		t.Fatal("expected an error")
	}
	if recovered {
		t.Fatal("a 2xx without a credential must not auto-redeem")
	}
}

func TestPayerServerRejectionRecovers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"error":"invalid token"}`)
	}))
	defer srv.Close()

	recovered := false
	payer := &SessionCredentialSource{
		CreateToken:  func(context.Context, string, uint64) (string, error) { return "tok", nil },
		RecoverToken: func(string, string, error) { recovered = true },
	}
	if _, err := payer.Credential(context.Background(), paidPeer(srv.URL)); err == nil {
		t.Fatal("expected an error")
	}
	if !recovered {
		t.Fatal("a rejected token should be recovered")
	}
}

func TestPayerMalformedJSONIsNotRecovered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `not-json`)
	}))
	defer srv.Close()

	recovered := false
	payer := &SessionCredentialSource{
		CreateToken:  func(context.Context, string, uint64) (string, error) { return "tok", nil },
		RecoverToken: func(string, string, error) { recovered = true },
	}
	if _, err := payer.Credential(context.Background(), paidPeer(srv.URL)); err == nil {
		t.Fatal("expected an error")
	}
	if recovered {
		t.Fatal("a 2xx malformed body is ambiguous and must not auto-redeem")
	}
}

func TestPayerUsesMinStepsAndRejectsMissingMint(t *testing.T) {
	var amount uint64
	payer := &SessionCredentialSource{
		CreateToken: func(_ context.Context, _ string, a uint64) (string, error) {
			amount = a
			return "tok", nil
		},
	}
	peer := paidPeer("http://127.0.0.1:1/")
	peer.MinSteps = 3
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"allotment":1,"credential":"x"}`))
	}))
	defer srv.Close()
	peer.PaymentEndpoint = srv.URL
	if _, err := payer.Credential(context.Background(), peer); err != nil {
		t.Fatal(err)
	}
	if amount != 6 {
		t.Fatalf("amount = %d, want 6 (2 sats x 3 min_steps)", amount)
	}

	bad := paidPeer(srv.URL)
	bad.Mint = ""
	if _, err := payer.Credential(context.Background(), bad); err == nil {
		t.Fatal("a paid peer without a mint must fail")
	}
}

func TestPayerPaymentURL(t *testing.T) {
	p := Peer{Endpoint: "203.0.113.10:65101"}
	if got := p.PaymentURL(); got != "http://203.0.113.10:2121/" {
		t.Fatalf("derived PaymentURL = %q", got)
	}
	p.PaymentEndpoint = "https://pay.example/session"
	if got := p.PaymentURL(); got != p.PaymentEndpoint {
		t.Fatalf("explicit PaymentURL = %q", got)
	}
}

func TestPayerCreateTokenErrorDoesNotRecover(t *testing.T) {
	payer := &SessionCredentialSource{
		CreateToken: func(context.Context, string, uint64) (string, error) {
			return "", errors.New("wallet empty")
		},
		RecoverToken: func(string, string, error) { t.Fatal("nothing to recover") },
	}
	if _, err := payer.Credential(context.Background(), paidPeer("http://127.0.0.1:1/")); err == nil ||
		!strings.Contains(err.Error(), "wallet empty") {
		t.Fatalf("err = %v", err)
	}
}

func TestPayerFeedsRehomer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"allotment":1048576,"metric":"bytes","credential":"eph-live"}`)
	}))
	defer srv.Close()

	cfg := rehomeConfig()
	cfg.Peers[0].Mint = "https://mint.test"
	cfg.Peers[0].PricePerStep = 1
	cfg.Peers[0].StepSize = 1 << 20
	cfg.Peers[0].PaymentEndpoint = srv.URL
	cfg.Peers[1].Mint = "https://mint.test"
	cfg.Peers[1].PricePerStep = 2
	cfg.Peers[1].StepSize = 1 << 20
	cfg.Peers[1].PaymentEndpoint = srv.URL

	payer := &SessionCredentialSource{
		CreateToken: func(context.Context, string, uint64) (string, error) { return "tok", nil },
	}
	applier := &recordApplier{}
	r := newTestRehomer(cfg, &fakeProber{}, payer, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(applier.creds) != 1 || applier.creds[0] != "eph-live" {
		t.Fatalf("rehomer did not receive the paid credential: %v", applier.creds)
	}
}

func TestRoutingCredentialsChoosesPaidOrStatic(t *testing.T) {
	paid := CredentialSourceFunc(func(context.Context, Peer) (string, error) { return "paid-cred", nil })
	static := CredentialSourceFunc(func(context.Context, Peer) (string, error) { return "static-cred", nil })
	r := RoutingCredentials{Paid: paid, Static: static}

	got, err := r.Credential(context.Background(), Peer{ID: "p", Mint: "https://mint", PricePerStep: 1, StepSize: 1})
	if err != nil || got != "paid-cred" {
		t.Fatalf("paid = %q, %v", got, err)
	}
	got, err = r.Credential(context.Background(), Peer{ID: "s", Credential: "seed"})
	if err != nil || got != "static-cred" {
		t.Fatalf("static = %q, %v", got, err)
	}
}

func TestPayerPerSessionEndpointReachesApplier(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"allotment":1,"metric":"bytes","credential":"eph","endpoint":"198.51.100.9:20001","method":"chacha20-ietf-poly1305"}`)
	}))
	defer srv.Close()

	cfg := rehomeConfig()
	peer := cfg.Peers[0]
	peer.Mint = "https://mint.test"
	peer.PricePerStep = 1
	peer.StepSize = 1 << 20
	peer.PaymentEndpoint = srv.URL
	cfg.Peers = []Peer{peer}

	payer := &SessionCredentialSource{
		CreateToken: func(context.Context, string, uint64) (string, error) { return "tok", nil },
	}
	applier := &recordApplier{}
	r := newTestRehomer(cfg, &fakeProber{}, payer, applier)
	if err := r.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(applier.starts) != 1 {
		t.Fatalf("starts = %v", applier.starts)
	}
	if applier.starts[0].Endpoint != "198.51.100.9:20001" ||
		applier.starts[0].Method != "chacha20-ietf-poly1305" {
		t.Fatalf("per-session endpoint not adopted: %+v", applier.starts[0])
	}
}
