package providercredit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testIMSI  = "001010000000001"
	testToken = "tok-SECRET-9f3a1c-DO-NOT-LEAK"
)

// writeCredFile writes a credential file and returns its path.
func writeCredFile(t *testing.T, dir, imsi, token string) string {
	t.Helper()
	path := filepath.Join(dir, "line.json")
	body, err := json.Marshal(map[string]string{"imsi": imsi, "token": token})
	if err != nil {
		t.Fatalf("marshal creds: %v", err)
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatalf("write creds: %v", err)
	}
	return path
}

// providerServer is the fake provider's HTTP surface. It records what it saw so
// tests can assert the wire contract without any real network access.
type providerServer struct {
	mu sync.Mutex

	topupCalls   int
	balanceCalls int
	statusCalls  int

	lastIMSI     string
	lastToken    string
	lastAmount   string
	lastCurrency string

	topupStatus   int
	balanceStatus int
	statusStatus  int
	topupBody     string
	balanceBody   string
	statusBody    string
	delay         time.Duration
}

func (p *providerServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/topup", func(w http.ResponseWriter, r *http.Request) {
		if p.delay > 0 {
			time.Sleep(p.delay)
		}
		p.mu.Lock()
		p.topupCalls++
		p.mu.Unlock()
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		p.lastIMSI = r.PostFormValue("imsi")
		p.lastAmount = r.PostFormValue("amount")
		p.lastCurrency = r.PostFormValue("currency")
		status, body := p.topupStatus, p.topupBody
		p.mu.Unlock()
		writeWire(w, status, body)
	})
	mux.HandleFunc("/api/v1/checkbalance", func(w http.ResponseWriter, r *http.Request) {
		if p.delay > 0 {
			time.Sleep(p.delay)
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		var seen struct{ IMSI, Token string }
		_ = json.Unmarshal(raw, &seen)
		p.mu.Lock()
		p.balanceCalls++
		p.lastIMSI = seen.IMSI
		p.lastToken = seen.Token
		status, body := p.balanceStatus, p.balanceBody
		p.mu.Unlock()
		writeWire(w, status, body)
	})
	mux.HandleFunc("/i/", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.statusCalls++
		status, body := p.statusStatus, p.statusBody
		p.mu.Unlock()
		writeWire(w, status, body)
	})
	return mux
}

func writeWire(w http.ResponseWriter, status int, body string) {
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func newHTTPProvider(t *testing.T, srv *httptest.Server, dir string, creds bool) *HTTPProvider {
	t.Helper()
	cfg := testConfig(t)
	cfg.APIBaseURL = srv.URL
	cfg.BTCPayBaseURL = srv.URL
	if creds {
		cfg.CredentialFile = writeCredFile(t, dir, testIMSI, testToken)
	} else {
		cfg.CredentialFile = filepath.Join(dir, "does-not-exist.json")
	}
	cfg.HTTPTimeoutSeconds = 2
	p, err := NewHTTPProvider(cfg)
	if err != nil {
		t.Fatalf("NewHTTPProvider: %v", err)
	}
	// The config demands https, so the fake serves TLS; trust its own
	// certificate and nothing else. There is no real network access here.
	p.client = srv.Client()
	p.client.Timeout = 2 * time.Second
	return p
}

// setupProvider starts the fake provider over TLS on loopback.
func setupProvider(t *testing.T) (*providerServer, *HTTPProvider, *httptest.Server) {
	t.Helper()
	ps := &providerServer{}
	srv := httptest.NewTLSServer(ps.handler())
	t.Cleanup(srv.Close)
	return ps, newHTTPProvider(t, srv, t.TempDir(), true), srv
}

// TestHTTPCreateInvoiceWireContract pins the create call: form-encoded imsi /
// amount / currency=USD, id read from data.id.
func TestHTTPCreateInvoiceWireContract(t *testing.T) {
	ps, p, _ := setupProvider(t)
	ps.topupBody = `{"data":{"id":"inv-abc-123"}}`

	inv, err := p.CreateInvoice(context.Background(), 1_500_000)
	if err != nil {
		t.Fatalf("CreateInvoice: %v", err)
	}
	if inv.ID != "inv-abc-123" {
		t.Fatalf("invoice id = %q", inv.ID)
	}
	if inv.ExpiresAt.IsZero() {
		t.Fatal("invoice has no expiry")
	}
	if ps.topupCalls != 1 {
		t.Fatalf("topup calls = %d", ps.topupCalls)
	}
	if ps.lastIMSI != testIMSI {
		t.Fatalf("imsi sent = %q", ps.lastIMSI)
	}
	if ps.lastAmount != "1.50" {
		t.Fatalf("amount sent = %q, want 1.50", ps.lastAmount)
	}
	if ps.lastCurrency != "USD" {
		t.Fatalf("currency sent = %q", ps.lastCurrency)
	}
}

// TestHTTPInvoiceStatusParsesDecimals asserts the status endpoint's JSON numbers
// are converted without float64 and that the state string is passed through
// verbatim for the normalisation table.
func TestHTTPInvoiceStatusParsesDecimals(t *testing.T) {
	ps, p, _ := setupProvider(t)
	ps.statusBody = `{"address":"lnbc1...","orderAmountFiat":1.5,"status":"Settled","paid":1.15,"due":0.35}`

	st, err := p.InvoiceStatus(context.Background(), "inv-1")
	if err != nil {
		t.Fatalf("InvoiceStatus: %v", err)
	}
	if st.State != "Settled" {
		t.Fatalf("state = %q", st.State)
	}
	if st.PaidMicroUSD != 1_150_000 {
		t.Fatalf("paid = %d, want 1150000", st.PaidMicroUSD)
	}
	if st.DueMicroUSD != 350_000 {
		t.Fatalf("due = %d, want 350000", st.DueMicroUSD)
	}
	if st.ID != "inv-1" {
		t.Fatalf("id = %q", st.ID)
	}
}

// TestHTTPInvoiceStatusAcceptsQuotedNumbers covers the string-typed variant.
func TestHTTPInvoiceStatusAcceptsQuotedNumbers(t *testing.T) {
	ps, p, _ := setupProvider(t)
	ps.statusBody = `{"status":"Confirmed","paid":"2.500000","due":"0"}`

	st, err := p.InvoiceStatus(context.Background(), "inv-2")
	if err != nil {
		t.Fatalf("InvoiceStatus: %v", err)
	}
	if st.PaidMicroUSD != 2_500_000 || st.DueMicroUSD != 0 {
		t.Fatalf("status = %+v", st)
	}
}

// TestHTTPBalanceParsesDecimalString pins the balance read: a decimal USD string
// floored to micro-USD, with the credential read from the file at call time.
func TestHTTPBalanceParsesDecimalString(t *testing.T) {
	ps, p, _ := setupProvider(t)
	ps.balanceBody = `{"data":{"BALANCE":"4.388"}}`

	got, err := p.BalanceMicroUSD(context.Background())
	if err != nil {
		t.Fatalf("BalanceMicroUSD: %v", err)
	}
	if got != 4_388_000 {
		t.Fatalf("balance = %d, want 4388000", got)
	}
	if ps.lastToken != testToken || ps.lastIMSI != testIMSI {
		t.Fatal("the credential sent was not the one in the credential file")
	}
}

// TestHTTPCredentialReadAtCallTime asserts a rotated credential file is picked
// up without rebuilding the provider.
func TestHTTPCredentialReadAtCallTime(t *testing.T) {
	ps, p, _ := setupProvider(t)
	ps.balanceBody = `{"data":{"BALANCE":"1.0"}}`

	if _, err := p.BalanceMicroUSD(context.Background()); err != nil {
		t.Fatalf("first balance: %v", err)
	}
	if ps.lastIMSI != testIMSI {
		t.Fatalf("first imsi = %q", ps.lastIMSI)
	}

	// Rotate the file in place: same path, new contents.
	body := `{"imsi":"001010000000002","token":"tok-rotated"}`
	if err := os.WriteFile(p.cfg.CredentialFile, []byte(body), 0600); err != nil {
		t.Fatalf("rotate creds: %v", err)
	}
	if _, err := p.BalanceMicroUSD(context.Background()); err != nil {
		t.Fatalf("second balance: %v", err)
	}
	if ps.lastIMSI != "001010000000002" {
		t.Fatalf("imsi after rotation = %q", ps.lastIMSI)
	}
}

// TestHTTPProviderUnavailableMapping covers 5xx, malformed bodies and a missing
// credential file: every one is ErrProviderUnavailable.
func TestHTTPProviderUnavailableMapping(t *testing.T) {
	ps, p, _ := setupProvider(t)

	ps.topupStatus = http.StatusInternalServerError
	ps.topupBody = `{"error":"boom"}`
	if _, err := p.CreateInvoice(context.Background(), 1_500_000); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("500 create error = %v, want ErrProviderUnavailable", err)
	}

	ps.topupStatus = http.StatusOK
	ps.topupBody = `not json`
	if _, err := p.CreateInvoice(context.Background(), 1_500_000); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("malformed create error = %v, want ErrProviderUnavailable", err)
	}

	ps.topupBody = `{"data":{"id":""}}`
	if _, err := p.CreateInvoice(context.Background(), 1_500_000); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("empty id error = %v, want ErrProviderUnavailable", err)
	}

	ps.statusStatus = http.StatusBadGateway
	ps.statusBody = `{}`
	if _, err := p.InvoiceStatus(context.Background(), "inv-1"); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("502 status error = %v, want ErrProviderUnavailable", err)
	}

	// Missing credential file: authenticated calls refuse, and the public
	// status call keeps working (it needs no credential).
	srv := httptest.NewTLSServer(ps.handler())
	t.Cleanup(srv.Close)
	noCreds := newHTTPProvider(t, srv, t.TempDir(), false)
	if _, err := noCreds.BalanceMicroUSD(context.Background()); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("missing credential file error = %v, want ErrProviderUnavailable", err)
	}
	ps.statusStatus = http.StatusOK
	ps.statusBody = `{"status":"New"}`
	if _, err := noCreds.InvoiceStatus(context.Background(), "inv-1"); err != nil {
		t.Fatalf("public status call failed without credentials: %v", err)
	}
}

// TestHTTPProviderTimeout: a call that outlives its context is unavailable, not
// a zero value.
func TestHTTPProviderTimeout(t *testing.T) {
	ps, p, _ := setupProvider(t)
	ps.delay = 300 * time.Millisecond
	ps.balanceBody = `{"data":{"BALANCE":"9.0"}}`

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := p.BalanceMicroUSD(ctx); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("timeout error = %v, want ErrProviderUnavailable", err)
	}
}

// TestNewHTTPProviderValidatesConfig: the real provider refuses an invalid
// config rather than failing later.
func TestNewHTTPProviderValidatesConfig(t *testing.T) {
	cfg := testConfig(t)
	cfg.APIBaseURL = "http://insecure.example"
	if _, err := NewHTTPProvider(cfg); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("error = %v, want ErrInvalidConfig", err)
	}
}

// Test 11: credential redaction. Every provider call is forced to fail, and the
// token must not appear in any error text.
func TestCredentialsNeverAppearInErrors(t *testing.T) {
	dir := t.TempDir()
	credPath := writeCredFile(t, dir, testIMSI, testToken)

	// A base URL that carries the credential as userinfo is the harshest case:
	// net/http's transport error text includes the URL.
	poisoned := "https://" + testIMSI + ":" + testToken + "@127.0.0.1:1/"
	cfg := testConfig(t)
	cfg.APIBaseURL = poisoned
	cfg.BTCPayBaseURL = poisoned
	cfg.CredentialFile = credPath
	cfg.HTTPTimeoutSeconds = 1
	p, err := NewHTTPProvider(cfg)
	if err != nil {
		t.Fatalf("NewHTTPProvider: %v", err)
	}

	errs := []error{}
	if _, err := p.CreateInvoice(context.Background(), 1_500_000); err != nil {
		errs = append(errs, err)
	}
	if _, err := p.BalanceMicroUSD(context.Background()); err != nil {
		errs = append(errs, err)
	}
	if _, err := p.InvoiceStatus(context.Background(), "inv-1"); err != nil {
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		t.Fatal("no provider call failed; the redaction test proved nothing")
	}
	for _, err := range errs {
		text := err.Error()
		for _, secret := range []string{testToken, testIMSI} {
			if strings.Contains(text, secret) {
				t.Fatalf("secret leaked into an error: %q", text)
			}
		}
	}

	// A malformed credential file must also not echo its contents.
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"imsi":"`+testIMSI+`","token":"`+testToken+`"`), 0600); err != nil {
		t.Fatalf("write bad creds: %v", err)
	}
	badCfg := testConfig(t)
	badCfg.CredentialFile = badPath
	badP, err := NewHTTPProvider(badCfg)
	if err != nil {
		t.Fatalf("NewHTTPProvider: %v", err)
	}
	_, err = badP.BalanceMicroUSD(context.Background())
	if err == nil {
		t.Fatal("malformed credential file was accepted")
	}
	if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), testIMSI) {
		t.Fatalf("credential contents leaked: %q", err)
	}
}

// TestRedactHelper pins the helper itself and the Stringer redactions.
func TestRedactHelper(t *testing.T) {
	const secret = "s3cr3t"
	if got := Redact("a s3cr3t b s3cr3t", secret); got != "a "+redactedToken+" b "+redactedToken {
		t.Fatalf("Redact = %q", got)
	}
	if got := Redact("nothing here", secret); got != "nothing here" {
		t.Fatalf("Redact changed text without a match: %q", got)
	}
	if got := Redact("anything", ""); got != "anything" {
		t.Fatalf("Redact with an empty secret = %q", got)
	}

	c := Credentials{IMSI: testIMSI, Token: testToken}
	for _, rendered := range []string{c.String(), c.GoString()} {
		if strings.Contains(rendered, testToken) || strings.Contains(rendered, testIMSI) {
			t.Fatalf("Credentials rendered a secret: %q", rendered)
		}
	}
	if got := redactf(c); strings.Contains(got, testToken) {
		t.Fatalf("formatted credentials leaked: %q", got)
	}
}

// redactf renders credentials the ways a log line would.
func redactf(c Credentials) string {
	return c.String() + " " + c.GoString()
}
