package salesgate

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubPolicy struct {
	d     Decision
	err   error
	panic bool
}

func (s stubPolicy) AllowSale(context.Context) (Decision, error) {
	if s.panic {
		panic("boom")
	}
	return s.d, s.err
}

// events is one shared ordered log across every surface. Without it an ordering
// assertion can only compare within one collaborator, which cannot see the order
// the gate actually used.
type events struct {
	mu   sync.Mutex
	seen []string
}

func (e *events) add(what string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seen = append(e.seen, what)
}

func (e *events) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.seen...)
}

type recordingAdvertiser struct {
	mu        sync.Mutex
	published int
	withdrawn int
	err       error
	log       *events
}

func (a *recordingAdvertiser) Publish(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return a.err
	}
	a.published++
	if a.log != nil {
		a.log.add("publish")
	}
	return nil
}

func (a *recordingAdvertiser) Withdraw(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.withdrawn++
	if a.log != nil {
		a.log.add("withdraw")
	}
	return nil
}

type recordingPayments struct {
	mu        sync.Mutex
	refused   int
	accepted  int
	order     []string
	refuseErr error
	log       *events
}

func (p *recordingPayments) RefuseSale(_ context.Context, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.order = append(p.order, "refuse")
	if p.log != nil {
		p.log.add("refuse-sale")
	}
	if p.refuseErr != nil {
		return p.refuseErr
	}
	p.refused++
	return nil
}

func (p *recordingPayments) AcceptSale(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.order = append(p.order, "accept")
	if p.log != nil {
		p.log.add("accept-sale")
	}
	p.accepted++
	return nil
}

// failingNotices always fails: the point is that a customer who cannot be told is
// not a reason to keep selling.
type failingNotices struct{ calls int }

func (n *failingNotices) Notify(context.Context, Notice) error {
	n.calls++
	return errors.New("no route to customer")
}

type recordingNotices struct {
	mu   sync.Mutex
	seen []Notice
	err  error
}

func (n *recordingNotices) Notify(_ context.Context, notice Notice) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.seen = append(n.seen, notice)
	return n.err
}

func newGate(t *testing.T, p Policy, a Advertiser, pay Payments, n Notices) *Gate {
	t.Helper()
	g, err := New(Gate{
		Policy: p, Advertiser: a, Payments: pay, Notices: n,
		Now: func() time.Time { return time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g
}

// The enforcement test. The notice sink fails; the sale is still refused and the
// advert still withdrawn. If this ever passes with Sell=true, a notice has become
// the mechanism.
func TestNoticeFailureCannotKeepTheShopOpen(t *testing.T) {
	adv := &recordingAdvertiser{}
	pay := &recordingPayments{}
	notices := &failingNotices{}
	g := newGate(t, stubPolicy{d: Decision{Sell: false, State: "down", Reason: "path down"}}, adv, pay, notices)

	out := g.Evaluate(context.Background())

	if out.Sell {
		t.Fatal("a failed notice kept selling")
	}
	if !out.SaleRefused || pay.refused != 1 {
		t.Fatal("the payment path was not closed")
	}
	if !out.AdvertWithdrawn || adv.withdrawn != 1 {
		t.Fatal("the advert was not withdrawn")
	}
	if out.NoticeErr == nil {
		t.Fatal("the failed notice was not reported")
	}
	if notices.calls != 1 {
		t.Fatalf("notice attempts = %d", notices.calls)
	}
}

// Money first: the purchase endpoint closes before the advert is withdrawn, because
// a lingering advert costs nothing while a lingering purchase endpoint takes money.
// The assertion reads ONE ordered log across both surfaces; comparing each
// collaborator's own counter cannot see the order the gate used.
func TestPaymentPathClosesBeforeTheAdvertWithdraws(t *testing.T) {
	log := &events{}
	adv := &recordingAdvertiser{log: log}
	pay := &recordingPayments{log: log}
	g := newGate(t, stubPolicy{d: Decision{Sell: false, State: "unknown", Reason: "no evidence"}}, adv, pay, nil)
	g.Evaluate(context.Background())

	got := log.all()
	if len(got) < 2 {
		t.Fatalf("too few events to order: %v", got)
	}
	if got[0] != "refuse-sale" {
		t.Fatalf("first action was %q; the purchase endpoint must close first", got[0])
	}
	if got[1] != "withdraw" {
		t.Fatalf("second action was %q; the advert must withdraw after the money path", got[1])
	}
	if pay.refused != 1 || adv.withdrawn != 1 {
		t.Fatal("both surfaces were not closed")
	}
}

// A policy that errors, panics or returns a zero value must not permit a sale.
func TestPolicyThatCannotAnswerDoesNotPermitASale(t *testing.T) {
	cases := map[string]Policy{
		"error": stubPolicy{err: errors.New("status file unreadable")},
		"panic": stubPolicy{panic: true},
		"zero":  stubPolicy{},
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			adv := &recordingAdvertiser{}
			pay := &recordingPayments{}
			g := newGate(t, p, adv, pay, nil)
			out := g.Evaluate(context.Background())
			if out.Sell || out.SaleAccepted {
				t.Fatal("a policy that could not answer admitted a sale")
			}
			if pay.refused != 1 || adv.withdrawn != 1 {
				t.Fatal("surfaces were not closed")
			}
			if name == "panic" {
				// A recovered panic must be surfaced as an error, not silently
				// presented as a zero-value decision.
				// The reason must name the panic path itself, not merely some
				// unavailability: only the recovery branch produces this wording.
				if !strings.Contains(out.Reason, "policy unavailable: salesgate: policy panicked") {
					t.Fatalf("panic was not surfaced through the recovery branch: %q", out.Reason)
				}
			}
		})
	}
}

// Failing to open the payment path is not permission to advertise.
func TestAdvertIsNotPublishedWhenThePaymentPathCannotOpen(t *testing.T) {
	adv := &recordingAdvertiser{}
	pay := &recordingPayments{refuseErr: nil}
	g := newGate(t, stubPolicy{d: Decision{Sell: true, State: "up", Reason: "carrying"}}, adv, pay, nil)
	// Make AcceptSale fail by pointing at a payments stub whose accept errors.
	g.Payments = &failingAccept{}
	out := g.Evaluate(context.Background())
	if out.AdvertPublished || adv.published != 0 {
		t.Fatal("advertised a sale whose payment path could not open")
	}
	if out.Sell {
		t.Fatal("reported a sellable state after the payment path failed")
	}
}

type failingAccept struct{}

func (failingAccept) RefuseSale(context.Context, string) error { return nil }
func (failingAccept) AcceptSale(context.Context) error         { return errors.New("gate busy") }

func TestNoticeCarriesTheDecisionNotAuthority(t *testing.T) {
	notices := &recordingNotices{}
	adv := &recordingAdvertiser{}
	pay := &recordingPayments{}
	g := newGate(t, stubPolicy{d: Decision{Sell: false, State: "degraded", Reason: "under-delivering"}}, adv, pay, notices)
	g.Evaluate(context.Background())
	if len(notices.seen) != 1 {
		t.Fatalf("notices = %d", len(notices.seen))
	}
	got := notices.seen[0]
	if got.State != "degraded" || got.Reason != "under-delivering" || got.At.IsZero() {
		t.Fatalf("notice lost the decision: %+v", got)
	}
}

// Closing takes one bad sample; reopening takes several good ones. The asymmetry is
// the point: slow to open costs sales, slow to close takes money for nothing.
func TestHysteresisIsSlowToOpenAndFastToClose(t *testing.T) {
	tr := NewTracker(Hysteresis{CloseAfter: 1, OpenAfter: 3})
	if tr.Open() {
		t.Fatal("tracker started open without evidence")
	}
	good := Decision{Sell: true, State: "up"}
	if tr.Observe(good) {
		t.Fatal("opened after one good sample")
	}
	if tr.Observe(good) {
		t.Fatal("opened after two good samples")
	}
	if !tr.Observe(good) {
		t.Fatal("did not open after the configured streak")
	}
	// One bad sample closes immediately.
	if tr.Observe(Decision{Sell: false, State: "down"}) {
		t.Fatal("stayed open after a bad sample")
	}
	// And one good sample must not reopen it.
	if tr.Observe(good) {
		t.Fatal("reopened after a single good sample")
	}
}

func TestHysteresisCannotBeConfiguredToIgnoreABadSample(t *testing.T) {
	tr := NewTracker(Hysteresis{CloseAfter: 0, OpenAfter: 0})
	if tr.Observe(Decision{Sell: true, State: "up"}) != true {
		t.Fatal("OpenAfter 0 did not open on the first good sample")
	}
	if tr.Observe(Decision{Sell: false, State: "down"}) {
		t.Fatal("CloseAfter 0 ignored a bad sample")
	}
}

func TestNewRefusesAGateMissingItsAuthority(t *testing.T) {
	if _, err := New(Gate{}); !errors.Is(err, ErrNoPolicy) {
		t.Fatalf("err = %v want ErrNoPolicy", err)
	}
	if _, err := New(Gate{Policy: stubPolicy{}}); !errors.Is(err, ErrNoAdvertiser) {
		t.Fatalf("err = %v want ErrNoAdvertiser", err)
	}
	if _, err := New(Gate{Policy: stubPolicy{}, Advertiser: &recordingAdvertiser{}}); !errors.Is(err, ErrNoPayments) {
		t.Fatalf("err = %v want ErrNoPayments", err)
	}
	// Notices are optional: a seller that cannot notify must still be able to stop.
	if _, err := New(Gate{Policy: stubPolicy{}, Advertiser: &recordingAdvertiser{}, Payments: &recordingPayments{}}); err != nil {
		t.Fatalf("a gate without notices was refused: %v", err)
	}
}

func TestLoopEvaluatesRepeatedlyAndHonoursCancellation(t *testing.T) {
	adv := &recordingAdvertiser{}
	pay := &recordingPayments{}
	g := newGate(t, stubPolicy{d: Decision{Sell: false, State: "down"}}, adv, pay, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var n int
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.Loop(ctx, 5*time.Millisecond, func(Outcome) {
			n++
			if n == 3 {
				cancel()
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Loop did not stop on cancellation")
	}
	if n < 3 {
		t.Fatalf("evaluations = %d want at least 3", n)
	}
}

// A notice sink that panics must not take the gate down with it. The surfaces are
// already closed by the time a notice is emitted, so a crash here would replace a
// controlled refusal with a process death in an unknown state.
type panickingNotices struct{}

func (panickingNotices) Notify(context.Context, Notice) error { panic("sink exploded") }

func TestPanickingNoticeSinkCannotPreventTheShutdown(t *testing.T) {
	adv := &recordingAdvertiser{}
	pay := &recordingPayments{}
	g := newGate(t, stubPolicy{d: Decision{Sell: false, State: "down", Reason: "path down"}}, adv, pay, panickingNotices{})
	out := g.Evaluate(context.Background())
	if out.Sell {
		t.Fatal("a panicking notice sink kept selling")
	}
	if pay.refused != 1 || adv.withdrawn != 1 {
		t.Fatal("surfaces were not closed because a notice panicked")
	}
	if out.NoticesPanicked != true {
		t.Fatal("the notice panic was not reported")
	}
}
