package providercredit

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"
)

// fakeProvider is the only Provider any test uses. It counts calls so tests can
// assert both "exactly one create" and "no second grant".
type fakeProvider struct {
	mu sync.Mutex

	createCalls  int
	statusCalls  int
	balanceCalls int

	invoice    Invoice
	createErr  error
	status     Status
	statusErr  error
	balance    uint64
	balanceErr error

	// balances, when non-nil, is consumed one value per BalanceMicroUSD call
	// and overrides balance.
	balances []uint64

	onCreate func()
}

func (f *fakeProvider) CreateInvoice(_ context.Context, amountMicroUSD uint64) (Invoice, error) {
	f.mu.Lock()
	f.createCalls++
	invoice, err, hook := f.invoice, f.createErr, f.onCreate
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return Invoice{}, err
	}
	if invoice.ID == "" {
		return Invoice{ID: "inv-default", ExpiresAt: time.Now().Add(time.Hour)}, nil
	}
	if invoice.ExpiresAt.IsZero() {
		invoice.ExpiresAt = time.Now().Add(time.Hour)
	}
	_ = amountMicroUSD
	return invoice, nil
}

func (f *fakeProvider) InvoiceStatus(_ context.Context, invoiceID string) (Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCalls++
	if f.statusErr != nil {
		return Status{}, f.statusErr
	}
	st := f.status
	if st.ID == "" {
		st.ID = invoiceID
	}
	return st, nil
}

func (f *fakeProvider) BalanceMicroUSD(_ context.Context) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.balanceCalls++
	if f.balanceErr != nil {
		return 0, f.balanceErr
	}
	if len(f.balances) > 0 {
		v := f.balances[0]
		f.balances = f.balances[1:]
		return v, nil
	}
	return f.balance, nil
}

func (f *fakeProvider) setBalance(v uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.balance = v
}

func (f *fakeProvider) setStatus(state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = Status{State: state}
}

func (f *fakeProvider) setBalanceErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.balanceErr = err
}

func (f *fakeProvider) setStatusErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusErr = err
}

func (f *fakeProvider) setCreateErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createErr = err
}

func (f *fakeProvider) counts() (create, status, balance int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.createCalls, f.statusCalls, f.balanceCalls
}

// fakeGranter records every grant and can be told to fail.
type fakeGranter struct {
	mu     sync.Mutex
	grants []grantCall
	err    error
}

type grantCall struct {
	Mac       string
	Allotment uint64
}

func (g *fakeGranter) GrantAllotment(mac string, allotment uint64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return g.err
	}
	g.grants = append(g.grants, grantCall{Mac: mac, Allotment: allotment})
	return nil
}

func (g *fakeGranter) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.grants)
}

func (g *fakeGranter) calls() []grantCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]grantCall(nil), g.grants...)
}

func (g *fakeGranter) setErr(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.err = err
}

const testPrice uint64 = 1100 // micro-USD per MB

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Enabled:             true,
		Provider:            "silentlink",
		BTCPayBaseURL:       "https://processor.example",
		APIBaseURL:          "https://api.example",
		CredentialFile:      "/etc/tollgate/line.json",
		PricePerMBMicroUSD:  testPrice,
		MinAmountMicroUSD:   100,
		MaxAmountMicroUSD:   20_000_000,
		PollIntervalSeconds: 5,
		CreditWaitSeconds:   180,
		StateFile:           "/tmp/state.json",
	}
}

func newTestManager(t *testing.T) (*Manager, *fakeProvider, *fakeGranter, *Store) {
	t.Helper()
	cfg := testConfig(t)
	store, err := OpenStore(t.TempDir() + "/provider_topup_state.json")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	p := &fakeProvider{}
	g := &fakeGranter{}
	m, err := New(cfg, p, store, g)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m, p, g, store
}

// amountForMB returns the smallest amount that buys exactly mb megabytes at the
// test price.
func amountForMB(mb uint64) uint64 { return mb * testPrice }

func mustOutcome(t *testing.T, m *Manager, id string) Outcome {
	t.Helper()
	out, err := m.Poll(context.Background(), id)
	if err != nil {
		t.Fatalf("Poll(%s): %v", id, err)
	}
	return out
}

func expectGrants(t *testing.T, g *fakeGranter, want int) {
	t.Helper()
	if got := g.count(); got != want {
		t.Fatalf("grant count = %d, want %d (%v)", got, want, g.calls())
	}
}

var errBoom = errors.New("boom")

// chmod is a tiny wrapper so tests read cleanly.
func chmod(path string, mode os.FileMode) error { return os.Chmod(path, mode) }

// mustStore opens a throwaway store for tests that only need a valid one.
func mustStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(t.TempDir() + "/provider_topup_state.json")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
