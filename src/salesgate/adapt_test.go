package salesgate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
)

// The zero value must be closed. A process that dies before its first evaluation
// refuses purchases, rather than serving them because nobody has said no yet. This
// is the difference between a gate and an ornament.
func TestZeroValueSwitchRefusesPurchases(t *testing.T) {
	var s SwitchPayments
	if _, ok := s.Allow(); ok {
		t.Fatal("the zero value allowed a purchase before any evidence was evaluated")
	}
	if reason, ok := s.Allow(); ok || reason == "" {
		t.Fatalf("closed switch must give a reason: %q", reason)
	}
	if err := s.AcceptToken(); !errors.Is(err, ErrPurchaseRefused) {
		t.Fatalf("err = %v want ErrPurchaseRefused", err)
	}
}

// Restart: a new SwitchPayments, as a fresh process would have, must be closed even
// though the previous process was open. Nothing about "it worked a minute ago"
// survives.
func TestSwitchDoesNotSurviveARestartOpen(t *testing.T) {
	old := &SwitchPayments{}
	if err := old.AcceptSale(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := old.Allow(); !ok {
		t.Fatal("switch did not open")
	}
	restarted := &SwitchPayments{}
	if _, ok := restarted.Allow(); ok {
		t.Fatal("a restart inherited an open gate")
	}
}

func TestSwitchReasonsReachTheCustomer(t *testing.T) {
	s := &SwitchPayments{}
	if err := s.RefuseSale(context.Background(), "the customer path is stale"); err != nil {
		t.Fatal(err)
	}
	reason, ok := s.Allow()
	if ok {
		t.Fatal("refused switch allowed a purchase")
	}
	if reason != "the customer path is stale" {
		t.Fatalf("reason = %q; the policy's own words must reach the customer", reason)
	}
	// Opening clears the stale reason.
	if err := s.AcceptSale(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Allow(); !ok {
		t.Fatal("switch did not open")
	}
	if open, reason := s.State(); !open || reason != "" {
		t.Fatalf("state after opening = %v %q", open, reason)
	}
}

// The adapter must not turn an uplink error, a nil policy or a non-permitting answer
// into permission.
func TestUplinkAdapterNeverInventsPermission(t *testing.T) {
	if d, err := FromUplink(nil).AllowSale(context.Background()); err != nil || d.Sell {
		t.Fatalf("nil policy produced %+v, %v", d, err)
	}
}

// A real uplink policy over absent evidence must close the gate. This is the
// end-to-end wiring test that was missing: evidence file missing -> no sale.
func TestMissingEvidenceClosesTheGate(t *testing.T) {
	up, err := uplink.NewPolicy(uplink.Policy{
		Source:                   uplink.FileEvidenceSource{Path: t.TempDir() + "/absent.json"},
		Now:                      time.Now,
		ExpectedPathID:           "br-lan",
		ExpectedBootID:           "boot-a",
		ExpectedConfigGeneration: 1,
		RequireEntitlement:       true,
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	pay := &SwitchPayments{}
	adv := &StaticAdvertiser{}
	g, err := New(Gate{Policy: FromUplink(up), Advertiser: adv, Payments: pay})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	out := g.Evaluate(context.Background())
	if out.Sell {
		t.Fatal("missing evidence produced a sale")
	}
	if _, ok := pay.Allow(); ok {
		t.Fatal("the payment switch is open with no evidence")
	}
	if adv.Listed() {
		t.Fatal("the router is advertising a sale it cannot deliver")
	}

	// And a purchase handler that asks the switch is refused.
	if err := pay.AcceptToken(); !errors.Is(err, ErrPurchaseRefused) {
		t.Fatalf("a purchase handler was not refused: %v", err)
	}
}

// The whole chain, end to end: a fresh on-disk envelope that is fresh and carrying
// opens the switch and lists the offer; then the evidence goes stale and both close.
func TestEvidenceLifecycleDrivesTheGate(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/uplink.json"
	now := time.Now()

	env := uplink.Envelope{
		SchemaVersion:    uplink.SchemaVersion,
		Source:           uplink.Source{Implementation: "test", Version: "0"},
		PathID:           "br-lan",
		BootID:           "boot-a",
		ConfigGeneration: 1,
		ObservedAt:       now.Format(time.RFC3339),
		ValidForMS:       1000,
		DeliveryState:    uplink.StateUp,
		CustomerPath: uplink.CustomerPath{
			EndpointClass: "public-http", AddressFamily: "ipv4", Attempts: 1,
			DNS:  uplink.StepResult{OK: true, TimeMS: 2},
			TCP:  uplink.StepResult{OK: true, TimeMS: 3},
			HTTP: uplink.StepResult{OK: true, TimeMS: 5, Bytes: 512},
		},
		Entitlement: &uplink.Entitlement{Package: "1gb", Bytes: 1_000_000_000},
	}
	if err := uplink.WriteEvidence(path, env); err != nil {
		t.Fatal(err)
	}

	clock := now
	up, err := uplink.NewPolicy(uplink.Policy{
		Source:                   uplink.FileEvidenceSource{Path: path},
		Now:                      func() time.Time { return clock },
		ExpectedPathID:           "br-lan",
		ExpectedBootID:           "boot-a",
		ExpectedConfigGeneration: 1,
		RequireEntitlement:       true,
		CheckEntitlement: func(context.Context, uplink.Envelope, time.Time) error {
			return nil // synthetic authority: this test is about wiring, not entitlement
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pay := &SwitchPayments{}
	adv := &StaticAdvertiser{}
	g, err := New(Gate{Policy: FromUplink(up), Advertiser: adv, Payments: pay, Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}

	out := g.Evaluate(context.Background())
	if !out.Sell || !out.SaleAccepted || !out.AdvertPublished {
		t.Fatalf("fresh carried evidence did not open the shop: %+v", out)
	}
	if _, ok := pay.Allow(); !ok {
		t.Fatal("switch is closed despite selling")
	}
	if !adv.Listed() {
		t.Fatal("advert not published despite selling")
	}

	// Time passes; the evidence is stale while the process keeps running.
	clock = now.Add(5 * time.Second)
	out = g.Evaluate(context.Background())
	if out.Sell {
		t.Fatal("stale evidence kept selling")
	}
	if _, ok := pay.Allow(); ok {
		t.Fatal("the payment switch stayed open on stale evidence")
	}
	if adv.Listed() {
		t.Fatal("the advert stayed listed on stale evidence")
	}
}
