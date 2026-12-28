package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/providercredit"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// The `/provider-invoice` contract, offline.
//
// Three properties are asserted, in the order they protect the router:
//
//  1. a DISABLED feature is inert: the route refuses with `provider-disabled`
//     and no provider client is ever constructed (no credential file opened, no
//     state file, no goroutine);
//  2. an amount outside the configured bounds is refused with its own code and
//     still costs no provider call — the check happens before construction;
//  3. a malformed request and an unknown invoice id are ordinary refusals (400 /
//     the refusal shape), never a panic and never a 500.
//
// The builder is a package variable precisely so (1) and (2) can be proven
// rather than inferred: a counter on the seam is the only way to observe "we
// did not construct the feature".

// stubProviderCreditBuilder replaces the real constructor and counts calls.
// build counts how many times construction was attempted; built is the manager
// it hands back (nil means "construction fails", the unavailable path).
type stubProviderCreditBuilder struct {
	mu    sync.Mutex
	build int
	built *providercredit.Manager
	err   error
}

func (s *stubProviderCreditBuilder) install(t *testing.T) {
	t.Helper()

	prev := buildProviderCreditManager
	buildProviderCreditManager = func(cfg config_manager.ProviderTopupConfig) (*providercredit.Manager, error) {
		s.mu.Lock()
		s.build++
		manager, err := s.built, s.err
		s.mu.Unlock()
		return manager, err
	}
	t.Cleanup(func() {
		buildProviderCreditManager = prev
		resetProviderCreditManager()
	})
	// A test must never observe a Manager a previous test left cached.
	resetProviderCreditManager()
}

func (s *stubProviderCreditBuilder) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.build
}

// fakeProvider is the smallest Provider that satisfies the interface. Every
// method fails loudly: these tests assert that the provider is NOT reached.
type fakeProvider struct {
	mu       sync.Mutex
	creates  int
	statuses int
	balances int
}

func (p *fakeProvider) CreateInvoice(ctx context.Context, amountMicroUSD uint64) (providercredit.Invoice, error) {
	p.mu.Lock()
	p.creates++
	p.mu.Unlock()
	return providercredit.Invoice{}, errors.New("fake provider: create must not be called")
}

func (p *fakeProvider) InvoiceStatus(ctx context.Context, invoiceID string) (providercredit.Status, error) {
	p.mu.Lock()
	p.statuses++
	p.mu.Unlock()
	return providercredit.Status{}, errors.New("fake provider: status must not be called")
}

func (p *fakeProvider) BalanceMicroUSD(ctx context.Context) (uint64, error) {
	p.mu.Lock()
	p.balances++
	p.mu.Unlock()
	return 0, errors.New("fake provider: balance must not be called")
}

func (p *fakeProvider) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.creates + p.statuses + p.balances
}

// fakeGranter satisfies providercredit.Granter; these tests never grant.
type fakeGranter struct{}

func (fakeGranter) GrantAllotment(macAddress string, allotment uint64) error {
	return errors.New("fake granter: grant must not be called")
}

// scriptedProvider is a Provider that answers: one invoice, one status state,
// one balance sequence. It is what lets the happy path run end to end offline.
type scriptedProvider struct {
	mu       sync.Mutex
	balances []uint64
	state    string
	creates  int
}

func (p *scriptedProvider) CreateInvoice(ctx context.Context, amountMicroUSD uint64) (providercredit.Invoice, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.creates++
	return providercredit.Invoice{
		ID:        "prov-invoice-1",
		Bolt11:    "lnbc1stub",
		ExpiresAt: time.Now().Add(15 * time.Minute),
	}, nil
}

func (p *scriptedProvider) InvoiceStatus(ctx context.Context, invoiceID string) (providercredit.Status, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return providercredit.Status{ID: invoiceID, State: p.state}, nil
}

func (p *scriptedProvider) setState(state string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = state
}

// BalanceMicroUSD walks the scripted sequence: the first call is the
// pre-payment baseline, every later call a post-settlement reading.
func (p *scriptedProvider) BalanceMicroUSD(ctx context.Context) (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.balances) == 0 {
		return 0, errors.New("scripted provider: balance script exhausted")
	}
	v := p.balances[0]
	if len(p.balances) > 1 {
		p.balances = p.balances[1:]
	}
	return v, nil
}

// recordingGranter records grants so a test can assert exactly-once.
type recordingGranter struct {
	mu     sync.Mutex
	grants []uint64
}

func (g *recordingGranter) GrantAllotment(macAddress string, allotment uint64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.grants = append(g.grants, allotment)
	return nil
}

func (g *recordingGranter) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.grants)
}

// providerTestConfig is an enabled, fully specified section pointed at a
// throwaway state file so construction (when a test allows it) is offline.
func providerTestConfig(t *testing.T) config_manager.ProviderTopupConfig {
	t.Helper()

	return config_manager.ProviderTopupConfig{
		Enabled:             true,
		Provider:            "silentlink",
		BTCPayBaseURL:       "https://processor.silent.link",
		APIBaseURL:          "https://silent.link",
		CredentialFile:      filepath.Join(t.TempDir(), "line.json"),
		StateFile:           filepath.Join(t.TempDir(), "state.json"),
		PricePerMBMicroUSD:  1100,
		MinAmountMicroUSD:   500_000,
		MaxAmountMicroUSD:   20_000_000,
		PollIntervalSeconds: 5,
		CreditWaitSeconds:   180,
	}
}

// useProviderTopupConfig installs cfg as the process config for the duration of
// the test. The handlers read it through providerTopupConfig(), which prefers a
// ConfigManager and falls back to mainConfig — a test process has no manager.
func useProviderTopupConfig(t *testing.T, cfg config_manager.ProviderTopupConfig) {
	t.Helper()

	prevManager, prevMain := configManager, mainConfig
	configManager = nil
	full := config_manager.NewDefaultConfig()
	full.ProviderTopup = cfg
	mainConfig = full
	t.Cleanup(func() {
		configManager, mainConfig = prevManager, prevMain
	})
}

// realManager builds an actual providercredit.Manager over an in-memory fake
// provider and a throwaway store, so a test that must reach the state machine
// can do so without a network or a credential file.
func realManager(t *testing.T, cfg config_manager.ProviderTopupConfig) (*providercredit.Manager, *fakeProvider) {
	t.Helper()

	store, err := providercredit.OpenStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	provider := &fakeProvider{}
	manager, err := providercredit.New(providerCreditConfig(cfg), provider, store, fakeGranter{})
	if err != nil {
		t.Fatalf("providercredit.New: %v", err)
	}
	return manager, provider
}

// refreshQuoteQuota gives each request in a table its own quota state. POST
// /provider-invoice goes through the same 6/min, burst-3 client bucket as
// /ln-invoice (that is the point of the middleware), and a table of eight
// malformed bodies from one client would otherwise measure the quota instead of
// the parsing it is testing.
func refreshQuoteQuota(t *testing.T) {
	t.Helper()

	quoteQuotas = newQuoteQuotaState(defaultQuoteQuotaLimits())
}

// providerInvoicePost issues one POST from a resolvable socket.
func providerInvoicePost(t *testing.T, ip, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/provider-invoice", strings.NewReader(body))
	req.RemoteAddr = ip + ":41234"
	w := httptest.NewRecorder()
	CorsMiddleware(handleProviderInvoiceRoute)(w, req)
	return w
}

// providerInvoicePoll issues one GET from a resolvable socket.
func providerInvoicePoll(t *testing.T, ip, id string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/provider-invoice?id="+id, nil)
	req.RemoteAddr = ip + ":41234"
	w := httptest.NewRecorder()
	CorsMiddleware(handleProviderInvoiceRoute)(w, req)
	return w
}

type providerInvoiceErrorBody struct {
	Status     int    `json:"status"`
	Error      string `json:"error"`
	Code       string `json:"code"`
	RetryAfter int    `json:"retry_after"`
}

func decodeProviderInvoiceError(t *testing.T, w *httptest.ResponseRecorder) providerInvoiceErrorBody {
	t.Helper()

	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body providerInvoiceErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not a JSON object: %v", w.Body.String(), err)
	}
	if body.Status != 0 {
		t.Errorf("refusal carries status=%d, want 0 (the refusal shape the portal parses)", body.Status)
	}
	if body.Code == "" {
		t.Errorf("refusal carries no `code`: %q", w.Body.String())
	}
	if body.Error == "" {
		t.Errorf("refusal carries no `error`: %q", w.Body.String())
	}
	return body
}

// A disabled feature refuses every request with its own code AND never
// constructs the provider — the whole point of the lazy build is that a router
// that never opted in does not open a credential file.
func TestProviderInvoiceDisabledRefusesAndConstructsNothing(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.9", "aa:bb:cc:11:22:9a")
	useQuoteQuotaState(t)

	cfg := providerTestConfig(t)
	cfg.Enabled = false
	useProviderTopupConfig(t, cfg)

	builder := &stubProviderCreditBuilder{}
	builder.install(t)

	w := providerInvoicePost(t, "192.168.7.9", `{"amount_usd":"1.50"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("POST status = %d, want %d (body: %s)", w.Code, http.StatusForbidden, w.Body.String())
	}
	body := decodeProviderInvoiceError(t, w)
	if body.Code != codeProviderDisabled {
		t.Fatalf("POST refusal code = %q, want %q", body.Code, codeProviderDisabled)
	}

	// The status poll must refuse the same way: a client that guessed an id must
	// not get a construction out of a disabled feature.
	poll := providerInvoicePoll(t, "192.168.7.9", "any-invoice")
	if poll.Code != http.StatusForbidden {
		t.Fatalf("GET status = %d, want %d", poll.Code, http.StatusForbidden)
	}
	if got := decodeProviderInvoiceError(t, poll).Code; got != codeProviderDisabled {
		t.Fatalf("GET refusal code = %q, want %q", got, codeProviderDisabled)
	}

	if calls := builder.calls(); calls != 0 {
		t.Fatalf("the provider-credit manager was constructed %d time(s) while the feature is disabled", calls)
	}
}

// An amount outside the configured bounds is refused with its own code and no
// provider call — not even a construction attempt.
func TestProviderInvoiceAmountOutOfRangeRefusesBeforeAnyProviderCall(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.10", "aa:bb:cc:11:22:9b")
	useQuoteQuotaState(t)

	cfg := providerTestConfig(t)
	useProviderTopupConfig(t, cfg)

	builder := &stubProviderCreditBuilder{}
	builder.install(t)

	for _, tc := range []struct{ name, body string }{
		// min is 0.50 USD, max is 20.00 USD.
		{"below min", `{"amount_usd":"0.49"}`},
		{"above max", `{"amount_usd":"20.01"}`},
		{"far above max", `{"amount_usd":"1000.00"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refreshQuoteQuota(t)
			w := providerInvoicePost(t, "192.168.7.10", tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d (body: %s)", w.Code, http.StatusBadRequest, w.Body.String())
			}
			if got := decodeProviderInvoiceError(t, w).Code; got != codeProviderAmountOutOfRange {
				t.Fatalf("refusal code = %q, want %q", got, codeProviderAmountOutOfRange)
			}
		})
	}

	if calls := builder.calls(); calls != 0 {
		t.Fatalf("an out-of-range amount constructed the provider-credit manager %d time(s)", calls)
	}
}

// A malformed or missing amount is a 400 with the refusal shape — never a panic
// and never a constructed feature.
func TestProviderInvoiceMalformedAmountIs400(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.11", "aa:bb:cc:11:22:9c")
	useQuoteQuotaState(t)

	cfg := providerTestConfig(t)
	useProviderTopupConfig(t, cfg)

	builder := &stubProviderCreditBuilder{}
	builder.install(t)

	for _, tc := range []struct{ name, body string }{
		{"empty body", ``},
		{"not json", `not json at all`},
		{"missing amount", `{}`},
		{"empty amount", `{"amount_usd":""}`},
		{"non-decimal", `{"amount_usd":"one fifty"}`},
		{"negative", `{"amount_usd":"-1.50"}`},
		{"two dots", `{"amount_usd":"1.5.0"}`},
		{"number not string", `{"amount_usd":1.5}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refreshQuoteQuota(t)
			w := providerInvoicePost(t, "192.168.7.11", tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d (body: %s)", w.Code, http.StatusBadRequest, w.Body.String())
			}
			if code := decodeProviderInvoiceError(t, w).Code; code == "" {
				t.Fatalf("refusal has no code: %q", w.Body.String())
			}
		})
	}

	if calls := builder.calls(); calls != 0 {
		t.Fatalf("a malformed amount constructed the provider-credit manager %d time(s)", calls)
	}
}

// An unknown invoice id is answered with the refusal shape (a 404 carrying a
// code), not a 500 and not an empty 200 a portal would poll forever.
func TestProviderInvoicePollUnknownIDIsRefusal(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.12", "aa:bb:cc:11:22:9d")
	useQuoteQuotaState(t)

	cfg := providerTestConfig(t)
	useProviderTopupConfig(t, cfg)

	manager, provider := realManager(t, cfg)
	builder := &stubProviderCreditBuilder{built: manager}
	builder.install(t)

	w := providerInvoicePoll(t, "192.168.7.12", "no-such-invoice")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d (body: %s)", w.Code, http.StatusNotFound, w.Body.String())
	}
	if got := decodeProviderInvoiceError(t, w).Code; got != codeProviderUnknownInvoice {
		t.Fatalf("refusal code = %q, want %q", got, codeProviderUnknownInvoice)
	}
	if calls := provider.calls(); calls != 0 {
		t.Fatalf("an unknown id cost %d provider call(s): the record lookup must come first", calls)
	}

	// A missing id is a 400, not a lookup of the empty string.
	req := httptest.NewRequest(http.MethodGet, "/provider-invoice", nil)
	req.RemoteAddr = "192.168.7.12:41234"
	rec := httptest.NewRecorder()
	CorsMiddleware(handleProviderInvoiceRoute)(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET without id status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

// A construction failure is an `provider-unavailable` refusal with a retry
// hint, not a 500 and not a panic.
func TestProviderInvoiceConstructionFailureIsUnavailable(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.13", "aa:bb:cc:11:22:9e")
	useQuoteQuotaState(t)

	cfg := providerTestConfig(t)
	useProviderTopupConfig(t, cfg)

	builder := &stubProviderCreditBuilder{err: fmt.Errorf("credential file is unreadable")}
	builder.install(t)

	w := providerInvoicePost(t, "192.168.7.13", `{"amount_usd":"1.50"}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d (body: %s)", w.Code, http.StatusServiceUnavailable, w.Body.String())
	}
	body := decodeProviderInvoiceError(t, w)
	if body.Code != codeProviderUnavailable {
		t.Fatalf("refusal code = %q, want %q", body.Code, codeProviderUnavailable)
	}
	if body.RetryAfter <= 0 {
		t.Fatal("an unavailable provider must advertise a retry hint, or a portal retries at its poll cadence")
	}
	// The construction error is a path-bearing message in the worst case; it
	// must not be echoed.
	if strings.Contains(w.Body.String(), "credential file is unreadable") {
		t.Fatalf("the response echoes the construction error: %q", w.Body.String())
	}
	if calls := builder.calls(); calls != 1 {
		t.Fatalf("construction attempted %d times for one request, want exactly 1", calls)
	}
}

// The happy path, end to end and offline: create -> poll (settled + sufficient
// balance delta) -> exactly one grant -> the poll reports access. This is the
// one test that proves the two halves of the feature are actually wired to each
// other rather than each being individually plausible.
func TestProviderInvoiceHappyPathGrantsOnce(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.20", "aa:bb:cc:11:22:a0")
	useQuoteQuotaState(t)

	cfg := providerTestConfig(t)
	useProviderTopupConfig(t, cfg)

	store, err := providercredit.OpenStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Baseline 0.000000, then 1.500000 after the customer pays 1.50 USD.
	provider := &scriptedProvider{
		balances: []uint64{0, 1_500_000},
		state:    "Settled",
	}
	granter := &recordingGranter{}
	manager, err := providercredit.New(providerCreditConfig(cfg), provider, store, granter)
	if err != nil {
		t.Fatalf("providercredit.New: %v", err)
	}

	builder := &stubProviderCreditBuilder{built: manager}
	builder.install(t)

	post := providerInvoicePost(t, "192.168.7.20", `{"amount_usd":"1.50"}`)
	if post.Code != http.StatusOK {
		t.Fatalf("POST status = %d, want 200 (body: %s)", post.Code, post.Body.String())
	}
	var created providerInvoiceResponse
	if err := json.Unmarshal(post.Body.Bytes(), &created); err != nil {
		t.Fatalf("POST body %q is not JSON: %v", post.Body.String(), err)
	}
	if created.Status != 1 || created.Quote != "prov-invoice-1" || created.Invoice != "lnbc1stub" {
		t.Fatalf("POST body = %s, want status 1 with the provider's invoice and BOLT11", post.Body.String())
	}
	if created.AmountUSD != "1.50" {
		t.Fatalf("amount_usd echoed as %q, want 1.50", created.AmountUSD)
	}
	if created.Expiry == 0 {
		t.Fatal("POST body carries no expiry: a portal cannot render a countdown")
	}

	poll := providerInvoicePoll(t, "192.168.7.20", created.Quote)
	if poll.Code != http.StatusOK {
		t.Fatalf("poll status = %d, want 200 (body: %s)", poll.Code, poll.Body.String())
	}
	var outcome providerInvoiceResponse
	if err := json.Unmarshal(poll.Body.Bytes(), &outcome); err != nil {
		t.Fatalf("poll body %q is not JSON: %v", poll.Body.String(), err)
	}
	if !outcome.AccessGranted || outcome.State != string(providercredit.RecordGranted) {
		t.Fatalf("poll body = %s, want access_granted with state %q", poll.Body.String(), providercredit.RecordGranted)
	}
	// 1_500_000 micro-USD at 1100 micro-USD/MB = 1363 MB (floored) = 1_363_000_000 bytes.
	if want := uint64(1363 * 1_000_000); outcome.Allotment != want {
		t.Fatalf("allotment = %d bytes, want %d", outcome.Allotment, want)
	}
	if outcome.Metric != "bytes" {
		t.Fatalf("metric = %q, want bytes", outcome.Metric)
	}

	// A second poll of a granted invoice must not grant again: the allotment
	// path is additive, so a re-grant is a free session.
	pollAgain := providerInvoicePoll(t, "192.168.7.20", created.Quote)
	if pollAgain.Code != http.StatusOK {
		t.Fatalf("second poll status = %d, want 200", pollAgain.Code)
	}
	if got := granter.count(); got != 1 {
		t.Fatalf("grant calls after two polls = %d, want exactly 1", got)
	}
	if provider.creates != 1 {
		t.Fatalf("provider create calls = %d, want exactly 1", provider.creates)
	}
}

// A poll from a DIFFERENT client than the one that created the quote is refused
// with the same answer as an unknown id, and never advances the record: an
// invoice id must not be a way to read (or drive) another device's purchase.
func TestProviderInvoicePollFromAnotherClientIsUnknown(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.22", "aa:bb:cc:11:22:a2")
	useQuoteQuotaState(t)

	cfg := providerTestConfig(t)
	useProviderTopupConfig(t, cfg)

	store, err := providercredit.OpenStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	provider := &scriptedProvider{balances: []uint64{7_000_000, 7_000_000}, state: "New"}
	granter := &recordingGranter{}
	manager, err := providercredit.New(providerCreditConfig(cfg), provider, store, granter)
	if err != nil {
		t.Fatalf("providercredit.New: %v", err)
	}
	if _, err := manager.RequestInvoice(context.Background(), "aa:bb:cc:11:22:a1", 1_500_000); err != nil {
		t.Fatalf("RequestInvoice for the owning client: %v", err)
	}

	builder := &stubProviderCreditBuilder{built: manager}
	builder.install(t)

	// The lease fixture names aa:bb:cc:11:22:a2 for 192.168.7.22, so this poll is
	// a different device from the one that created the invoice.
	w := providerInvoicePoll(t, "192.168.7.22", "prov-invoice-1")
	if w.Code != http.StatusNotFound {
		t.Fatalf("poll from another client status = %d, want 404 (body: %s)", w.Code, w.Body.String())
	}
	if got := decodeProviderInvoiceError(t, w).Code; got != codeProviderUnknownInvoice {
		t.Fatalf("refusal code = %q, want %q", got, codeProviderUnknownInvoice)
	}
	if grants := granter.count(); grants != 0 {
		t.Fatalf("a cross-client poll granted %d time(s)", grants)
	}
	record, err := manager.Record("prov-invoice-1")
	if err != nil {
		t.Fatalf("Record after the cross-client poll: %v", err)
	}
	if record.State != providercredit.RecordCreated {
		t.Fatalf("the cross-client poll advanced the record to %q, want %q", record.State, providercredit.RecordCreated)
	}
}

// A cached Manager must not combine the route's live bounds with its original
// construction-time price or timing. One live snapshot drives the POST and each
// poll, so an operator edit changes MB conversion and Retry-After together.
func TestProviderInvoiceCachedManagerUsesLiveConfigAfterEdit(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.24", "aa:bb:cc:11:22:a4")
	useQuoteQuotaState(t)

	initial := providerTestConfig(t)
	useProviderTopupConfig(t, initial)

	store, err := providercredit.OpenStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	provider := &scriptedProvider{balances: []uint64{0, 1_500_000}, state: "New"}
	granter := &recordingGranter{}
	manager, err := providercredit.New(providerCreditConfig(initial), provider, store, granter)
	if err != nil {
		t.Fatalf("providercredit.New: %v", err)
	}
	builder := &stubProviderCreditBuilder{built: manager}
	builder.install(t)

	// Edit only the live config after the Manager was constructed. The old
	// behaviour still priced at 1100 and returned no configured retry hint.
	updated := initial
	updated.PricePerMBMicroUSD = 2200
	updated.PollIntervalSeconds = 17
	updated.CreditWaitSeconds = 31
	mainConfig.ProviderTopup = updated

	post := providerInvoicePost(t, "192.168.7.24", `{"amount_usd":"1.50"}`)
	if post.Code != http.StatusOK {
		t.Fatalf("POST status = %d, want 200 (body: %s)", post.Code, post.Body.String())
	}
	var created providerInvoiceResponse
	if err := json.Unmarshal(post.Body.Bytes(), &created); err != nil {
		t.Fatalf("POST body %q is not JSON: %v", post.Body.String(), err)
	}

	waiting := providerInvoicePoll(t, "192.168.7.24", created.Quote)
	if waiting.Code != http.StatusOK {
		t.Fatalf("waiting poll status = %d (body: %s)", waiting.Code, waiting.Body.String())
	}
	var waitingBody providerInvoiceResponse
	if err := json.Unmarshal(waiting.Body.Bytes(), &waitingBody); err != nil {
		t.Fatalf("waiting poll body %q is not JSON: %v", waiting.Body.String(), err)
	}
	if waitingBody.State != string(providercredit.RecordCreated) || waitingBody.RetryAfter != 17 {
		t.Fatalf("waiting poll = %s, want created with retry_after=17", waiting.Body.String())
	}
	if got := waiting.Header().Get("Retry-After"); got != "17" {
		t.Fatalf("Retry-After header = %q, want 17", got)
	}

	provider.setState("Settled")
	settled := providerInvoicePoll(t, "192.168.7.24", created.Quote)
	if settled.Code != http.StatusOK {
		t.Fatalf("settled poll status = %d (body: %s)", settled.Code, settled.Body.String())
	}
	var outcome providerInvoiceResponse
	if err := json.Unmarshal(settled.Body.Bytes(), &outcome); err != nil {
		t.Fatalf("settled poll body %q is not JSON: %v", settled.Body.String(), err)
	}
	// 1_500_000 / 2200 = 681 whole MB at the EDITED price. The frozen
	// construction-time price would incorrectly return 1363 MB.
	if want := uint64(681 * providercredit.BytesPerMB); outcome.Allotment != want || !outcome.AccessGranted {
		t.Fatalf("settled outcome = %+v, want granted allotment %d", outcome, want)
	}
	if got := granter.count(); got != 1 {
		t.Fatalf("grant count = %d, want 1", got)
	}
	if got := builder.calls(); got != 1 {
		t.Fatalf("Manager constructions = %d, want one cached instance", got)
	}
}
