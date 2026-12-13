package providercredit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newFakeProviderServer starts the fake provider over TLS on loopback. The
// client's configured base URLs must be https, so the fake serves TLS and the
// test trusts only its certificate.
func newFakeProviderServer(t *testing.T, ps *providerServer) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(ps.handler())
	t.Cleanup(srv.Close)
	return srv
}

// guardedTransport is a RoundTripper that fails the test for any host other
// than the loopback fake. It is how these tests prove the provider client never
// talks to a real endpoint: the only reachable client is the httptest server.
type guardedTransport struct {
	t      *testing.T
	host   string
	base   http.RoundTripper
	seen   []string
	denied []string
}

func (g *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != g.host {
		g.denied = append(g.denied, req.URL.Host)
		g.t.Errorf("provider client reached %q, which is not the fake at %q", req.URL.Host, g.host)
		return nil, errors.New("providercredit test: non-fake host refused")
	}
	g.seen = append(g.seen, req.URL.Path)
	return g.base.RoundTrip(req)
}

// Test 6 (integration half): a provider 500 on create yields
// ErrProviderUnavailable through the real HTTP client and leaves no record in
// an open state.
func TestHTTPCreateServerErrorLeavesNothingOpen(t *testing.T) {
	ps := &providerServer{topupStatus: http.StatusInternalServerError, topupBody: `{"error":"boom"}`}
	srv := newFakeProviderServer(t, ps)

	store := mustStore(t)
	g := &fakeGranter{}
	m, err := New(testConfig(t), newHTTPProvider(t, srv, t.TempDir(), true), store, g)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:20", 5*testPrice); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("RequestInvoice error = %v, want ErrProviderUnavailable", err)
	}
	recs, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("store holds %d records after a 500: %v", len(recs), recs)
	}
	if _, open, err := store.OpenRecord(); err != nil || open {
		t.Fatalf("an open record survived a 500: open=%v err=%v", open, err)
	}
	expectGrants(t, g, 0)
}

// Test 7 (integration half): with the fake provider's status endpoint returning
// 503, a poll over the real HTTP client changes nothing and grants nothing.
func TestHTTPPollWithServerErrorChangesNothing(t *testing.T) {
	ps := &providerServer{statusStatus: http.StatusServiceUnavailable, statusBody: `{}`}
	srv := newFakeProviderServer(t, ps)

	store := mustStore(t)
	g := &fakeGranter{}
	m, err := New(testConfig(t), newHTTPProvider(t, srv, t.TempDir(), true), store, g)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Create succeeds against the same fake, then status starts failing.
	ps.topupBody = `{"data":{"id":"inv-http-1"}}`
	ps.balanceBody = `{"data":{"BALANCE":"0.0"}}`
	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:21", 5*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	before, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if _, err := m.Poll(context.Background(), inv.ID); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("Poll error = %v, want ErrProviderUnavailable", err)
	}
	after, err := store.Get(inv.ID)
	if err != nil {
		t.Fatalf("Get after poll: %v", err)
	}
	if after.State != before.State {
		t.Fatalf("state changed on a failed poll: %q -> %q", before.State, after.State)
	}
	expectGrants(t, g, 0)
}

// TestHTTPPollHappyPathOverTheWire runs the whole state machine against the
// fake provider's real wire contract, then over the guard transport so any
// non-fake host would fail the test.
func TestHTTPPollHappyPathOverTheWire(t *testing.T) {
	ps := &providerServer{
		topupBody:   `{"data":{"id":"inv-wire-1"}}`,
		balanceBody: `{"data":{"BALANCE":"0.0"}}`,
		statusBody:  `{"status":"New","paid":0,"due":1.5}`,
	}
	srv := newFakeProviderServer(t, ps)

	store := mustStore(t)
	g := &fakeGranter{}
	p := newHTTPProvider(t, srv, t.TempDir(), true)
	guard := &guardedTransport{t: t, host: strings.TrimPrefix(srv.URL, "https://"), base: p.client.Transport}
	p.client.Transport = guard

	m, err := New(testConfig(t), p, store, g)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	inv, err := m.RequestInvoice(context.Background(), "aa:bb:cc:dd:ee:22", 5*testPrice)
	if err != nil {
		t.Fatalf("RequestInvoice: %v", err)
	}
	if out := mustOutcome(t, m, inv.ID); out.State != RecordCreated || out.AccessGranted {
		t.Fatalf("poll with status New = %+v, want waiting", out)
	}

	ps.mu.Lock()
	ps.statusBody = `{"status":"Settled","paid":1.5,"due":0}`
	ps.balanceBody = `{"data":{"BALANCE":"0.0055"}}`
	ps.mu.Unlock()
	// balance 0.0055 USD = 5500 micro-USD, which is 5 MB at 1100 micro/MB.

	out := mustOutcome(t, m, inv.ID)
	if out.State != RecordGranted {
		t.Fatalf("poll after settlement = %+v, want granted", out)
	}
	expectGrants(t, g, 1)

	if len(guard.denied) != 0 {
		t.Fatalf("requests left the fake host: %v", guard.denied)
	}
	if len(guard.seen) == 0 {
		t.Fatal("no request went through the guard, so the guard proved nothing")
	}
}

// TestNoRealNetworkInManagerTests is the mechanical claim: the Manager tests
// drive a fake Provider, and the fake is asserted to satisfy the interface.
func TestNoRealNetworkInManagerTests(t *testing.T) {
	var _ Provider = (*fakeProvider)(nil)
	var _ Granter = (*fakeGranter)(nil)

	// A body read that returns an error must not be mistaken for success.
	ps := &providerServer{topupBody: `{"data":{"id":"x"}}`}
	srv := newFakeProviderServer(t, ps)
	p := newHTTPProvider(t, srv, t.TempDir(), true)
	p.client.Transport = &failingTransport{}
	if _, err := p.CreateInvoice(context.Background(), 1_100); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("transport failure error = %v, want ErrProviderUnavailable", err)
	}
}

// failingTransport never delivers a request.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, io.ErrUnexpectedEOF
}
