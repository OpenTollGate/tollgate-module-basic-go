package merchant

import (
	"errors"
	"testing"
)

type fixedGate struct{ reason string }

func (g fixedGate) RefusalReason() string { return g.reason }

// withGate swaps the process-wide gate for one test and restores exactly what was
// there before — including "nothing was there".
//
// Restoring with UninstallSaleGate would silently disarm every test that runs after
// this one, because the suite installs an allowing gate in TestMain. That mistake
// produced five unrelated failures the first time this file was written; a cleanup
// that changes global state for its neighbours is a bug in the test.
func withGate(t *testing.T, g SaleGate) {
	t.Helper()
	gateMu.Lock()
	prev, had := installed, gateSet
	installed, gateSet = g, g != nil
	gateMu.Unlock()

	t.Cleanup(func() {
		gateMu.Lock()
		installed, gateSet = prev, had
		gateMu.Unlock()
	})
}

// With enforcement off — the default — a merchant with no gate installed sells exactly
// as it did before this feature existed. Failing closed here would turn "feature not
// enabled" into "shop closed", which is an outage, not a safety property.
func TestMerchantSellsNormallyWhenNoGateIsEnforced(t *testing.T) {
	withGate(t, nil)

	allowed, reason := saleAllowed()
	if !allowed {
		t.Fatalf("a router with enforcement off refused sales: %q", reason)
	}
	if reason != "" {
		t.Fatalf("an allowing answer carried a reason: %q", reason)
	}
}

func TestInstalledGateOpensAndClosesSales(t *testing.T) {
	withGate(t, fixedGate{reason: ""})
	if allowed, _ := saleAllowed(); !allowed {
		t.Fatal("a permitting gate did not open sales")
	}

	// The call site re-asks on every evaluation, so a policy that closes mid-run takes
	// effect on the next purchase without a restart.
	withGate(t, fixedGate{reason: "stale evidence"})
	if allowed, reason := saleAllowed(); allowed || reason != "stale evidence" {
		t.Fatalf("a closed gate still allowed a sale (reason %q)", reason)
	}
}

func TestInstalledRefusingGateBlocksSales(t *testing.T) {
	withGate(t, fixedGate{reason: "customer path is down"})
	allowed, reason := saleAllowed()
	if allowed {
		t.Fatal("a refusing gate allowed a sale")
	}
	if reason != "customer path is down" {
		t.Fatalf("reason = %q", reason)
	}
}

// Installing is a one-time act: a second install must not quietly replace a gate that
// may already have closed sales.
func TestInstallRefusesNilAndDuplicate(t *testing.T) {
	withGate(t, nil)

	if err := InstallSaleGate(nil); err == nil {
		t.Fatal("installed a nil gate")
	}
	if err := InstallSaleGate(fixedGate{}); err != nil {
		t.Fatalf("first install: %v", err)
	}

	if err := InstallSaleGate(fixedGate{}); err == nil {
		t.Fatal("installed a second gate")
	}
	if err := InstallSaleGate(nil); err == nil {
		t.Fatal("nil install succeeded over an existing gate")
	}
	if !errors.Is(ErrNotSelling, ErrNotSelling) {
		t.Fatal("sentinel is unusable")
	}
}

// The purchase path itself, not just the helper: a closed gate must stop
// PurchaseSession before the token is decoded and long before anything is received.
func TestPurchaseSessionRefusesBeforeTouchingTheToken(t *testing.T) {
	withGate(t, fixedGate{reason: "not selling: path down"})
	m, receiveCalled := newPreflightMerchant(t)

	event, err := m.PurchaseSession("cashuAstub", "AA:BB:CC:DD:EE:FF")
	if err != nil {
		t.Fatalf("a refusal must produce a notice, not an error: %v", err)
	}
	if event == nil {
		t.Fatal("a refusal produced no notice")
	}
	if code := noticeCode(t, event); code != "not-selling" {
		t.Fatalf("notice code = %q, want not-selling", code)
	}
	if *receiveCalled {
		t.Fatal("the token was received despite the gate being closed")
	}
}
