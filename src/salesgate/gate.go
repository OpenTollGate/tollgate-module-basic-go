// Package salesgate enforces the seller policy that package uplink decides.
//
// The distinction this package exists to keep: a customer notice is an OUTPUT of
// the decision, never the mechanism. Withholding the sale is the mechanism, and it
// must happen whether or not any notice reaches anyone. A test in this package
// delivers a notice to a sink that always fails, and requires the sale to be
// refused anyway.
//
// Every collaborator is an interface so a shared spec can replace it: the policy
// that decides, the advertiser that publishes, the payment path that accepts, and
// the notice sink that informs.
package salesgate

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Decision is the minimum a policy must say. It mirrors uplink.Decision without
// importing it, so the two packages can evolve independently while a spec is being
// argued.
type Decision struct {
	// Sell is whether a NEW paid sale may start.
	Sell bool
	// Reason is for a human; it is never parsed by this package.
	Reason string
	// State is the delivery state the decision was derived from, for the advert
	// and the notice.
	State string
}

// Policy answers whether new sales are allowed. It must fail closed: an error, a
// missing answer or a panic in this collaborator must not admit a sale, which is
// why this package treats only an explicit Sell=true as permission.
type Policy interface {
	AllowSale(ctx context.Context) (Decision, error)
}

// Advertiser publishes and withdraws the seller's paid listing.
type Advertiser interface {
	// Publish advertises the offer.
	Publish(ctx context.Context) error
	// Withdraw stops advertising. It is idempotent: withdrawing twice is fine.
	Withdraw(ctx context.Context) error
}

// Payments is the payment path's gate. RefuseSale must make the path decline new
// purchases; it must not cancel sessions already paid for.
type Payments interface {
	RefuseSale(ctx context.Context, reason string) error
	AcceptSale(ctx context.Context) error
}

// Notices informs customers. A notice sink is allowed to fail: a customer who
// cannot be told is not a reason to keep selling.
type Notices interface {
	Notify(ctx context.Context, notice Notice) error
}

// Notice is what a customer is told. It carries no authority.
type Notice struct {
	State  string
	Reason string
	At     time.Time
}

// ErrNoPolicy and friends are construction errors: a gate without its parts cannot
// enforce anything, so it refuses to exist rather than silently doing nothing.
var (
	ErrNoPolicy     = errors.New("salesgate: no policy")
	ErrNoAdvertiser = errors.New("salesgate: no advertiser")
	ErrNoPayments   = errors.New("salesgate: no payment gate")
)

// Gate applies one policy decision to the seller's real surfaces.
type Gate struct {
	Policy     Policy
	Advertiser Advertiser
	Payments   Payments
	Notices    Notices
	Now        func() time.Time
}

// New validates the collaborators that carry authority. Notices may be nil: a
// seller that cannot notify anyone must still be able to stop selling.
func New(g Gate) (*Gate, error) {
	if g.Policy == nil {
		return nil, ErrNoPolicy
	}
	if g.Advertiser == nil {
		return nil, ErrNoAdvertiser
	}
	if g.Payments == nil {
		return nil, ErrNoPayments
	}
	if g.Now == nil {
		g.Now = time.Now
	}
	return &g, nil
}

// Outcome records what one evaluation did. It is returned so a caller can report
// and test each surface separately: the three effects are independent and a test
// must be able to see that.
type Outcome struct {
	Sell            bool
	State           string
	Reason          string
	AdvertWithdrawn bool
	AdvertPublished bool
	SaleRefused     bool
	SaleAccepted    bool
	// NoticeErr is the notice sink's failure, if any. It never changes Sell.
	NoticeErr error
	// NoticesPanicked is true when the sink panicked. Also does not change Sell.
	NoticesPanicked bool
	// Errors that do not change the decision but must be visible.
	AdvertErr  error
	PaymentErr error
}

// Evaluate applies the policy once.
//
// The ordering is deliberate: the payment path is closed FIRST when selling is
// refused, because a payment path that is still open can take money during the
// time an advert withdrawal takes to propagate. An advert that lingers is a
// nuisance; a purchase endpoint that lingers takes money.
func (g *Gate) Evaluate(ctx context.Context) Outcome {
	out := Outcome{}
	decision, err := g.safeDecision(ctx)
	if err != nil {
		// A policy that cannot answer has not permitted a sale.
		decision = Decision{Sell: false, State: "unknown", Reason: "policy unavailable: " + err.Error()}
	}
	out.Sell = decision.Sell
	out.State = decision.State
	out.Reason = decision.Reason

	if !decision.Sell {
		if err := g.Payments.RefuseSale(ctx, decision.Reason); err != nil {
			out.PaymentErr = err
		} else {
			out.SaleRefused = true
		}
		if err := g.Advertiser.Withdraw(ctx); err != nil {
			out.AdvertErr = err
		} else {
			out.AdvertWithdrawn = true
		}
		// The notice is emitted AFTER the money path is closed, and its failure is
		// recorded without changing anything above.
		if g.Notices != nil {
			out.NoticeErr, out.NoticesPanicked = safeNotify(ctx, g.Notices, Notice{
				State: decision.State, Reason: decision.Reason, At: g.Now(),
			})
		}
		return out
	}

	if err := g.Payments.AcceptSale(ctx); err != nil {
		// Failing to open the payment path is not permission to advertise a sale
		// that cannot be completed.
		out.PaymentErr = err
		out.Sell = false
		if err := g.Advertiser.Withdraw(ctx); err != nil {
			out.AdvertErr = err
		}
		return out
	}
	out.SaleAccepted = true
	if err := g.Advertiser.Publish(ctx); err != nil {
		// The sale is sellable but not findable. Recorded, not hidden.
		out.AdvertErr = err
		return out
	}
	out.AdvertPublished = true
	return out
}

// safeNotify calls the notice sink, turning a panic into a reported condition. The
// surfaces are already closed before this runs, so a crash here would replace a
// controlled refusal with a process death in an unknown state.
func safeNotify(ctx context.Context, n Notices, notice Notice) (err error, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			err = fmt.Errorf("salesgate: notice sink panicked: %v", r)
		}
	}()
	return n.Notify(ctx, notice), false
}

// safeDecision turns a panicking policy into an error rather than a crash. A
// process that dies mid-evaluation leaves its last state in place, which is not
// necessarily closed.
func (g *Gate) safeDecision(ctx context.Context) (d Decision, err error) {
	defer func() {
		if r := recover(); r != nil {
			d, err = Decision{}, fmt.Errorf("salesgate: policy panicked: %v", r)
		}
	}()
	return g.Policy.AllowSale(ctx)
}

// Loop evaluates on an interval until ctx is done. It is the shape a router needs:
// the policy is re-asked, not cached, because freshness expires while a process
// keeps running.
func (g *Gate) Loop(ctx context.Context, every time.Duration, onOutcome func(Outcome)) {
	if every <= 0 {
		every = 15 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if out := g.Evaluate(ctx); onOutcome != nil {
			onOutcome(out)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Hysteresis is the seller's own choice about flapping. It is deliberately not in
// the policy: a spec should not need to agree on how many bad samples in a row
// close a shop.
//
// The safety asymmetry is what makes the defaults what they are: closing requires
// ONE bad sample, reopening requires several good ones. Being slow to open costs
// sales; being slow to close takes money for something not delivered.
type Hysteresis struct {
	// CloseAfter is how many consecutive non-selling evaluations close the gate.
	// Values below 1 are treated as 1: there is no safe setting that ignores a bad
	// sample.
	CloseAfter int
	// OpenAfter is how many consecutive selling evaluations are needed to reopen.
	OpenAfter int
}

// Tracker applies hysteresis to a stream of decisions.
type Tracker struct {
	H Hysteresis
	// open is the tracked state; it starts closed because nothing has been proven.
	open       bool
	badStreak  int
	goodStreak int
	mu         sync.Mutex
}

// NewTracker returns a tracker that starts closed.
func NewTracker(h Hysteresis) *Tracker {
	if h.CloseAfter < 1 {
		h.CloseAfter = 1
	}
	if h.OpenAfter < 1 {
		h.OpenAfter = 1
	}
	return &Tracker{H: h}
}

// Observe folds one decision in and reports whether the tracked gate is open.
func (t *Tracker) Observe(d Decision) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !d.Sell {
		t.goodStreak = 0
		t.badStreak++
		if t.badStreak >= t.H.CloseAfter {
			t.open = false
		}
		return t.open
	}
	t.badStreak = 0
	t.goodStreak++
	if t.goodStreak >= t.H.OpenAfter {
		t.open = true
	}
	return t.open
}

// Open reports the tracked state without observing anything.
func (t *Tracker) Open() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.open
}
