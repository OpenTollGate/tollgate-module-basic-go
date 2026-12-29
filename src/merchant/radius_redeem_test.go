package merchant

import (
	"errors"
	"sync"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollwallet"
)

// The RADIUS redemption seam must behave exactly like the portal's receive:
// the wallet is the replay authority, and one note can never be in flight
// twice (#639). These tests reuse the duplicate-guard wallet so the guard is
// the same one the portal path is measured against.

func TestRedeemRadiusTokenUninitialized(t *testing.T) {
	var nilMerchant *Merchant
	if _, err := nilMerchant.RedeemRadiusToken("cashuBnote"); err == nil {
		t.Fatal("a nil merchant redeemed a token")
	}
	if _, err := (&Merchant{}).RedeemRadiusToken("cashuBnote"); err == nil {
		t.Fatal("a merchant without a wallet redeemed a token")
	}
}

type radiusDecodeFailWallet struct{ tollwallet.WalletPort }

func (radiusDecodeFailWallet) DecodeToken(string) (tollwallet.Token, error) {
	return nil, errors.New("not a cashu token")
}

func TestRedeemRadiusTokenDecodeFailure(t *testing.T) {
	m := &Merchant{tollwallet: radiusDecodeFailWallet{}}
	if _, err := m.RedeemRadiusToken("not-a-token"); err == nil {
		t.Fatal("an undecodable token was redeemed")
	}
}

func TestRedeemRadiusTokenSuccess(t *testing.T) {
	w := &scriptedReceiveWallet{outcomes: []receiveResult{{amount: 8}}}
	m := &Merchant{tollwallet: w}

	amount, err := m.RedeemRadiusToken("cashuBnote")
	if err != nil || amount != 8 {
		t.Fatalf("RedeemRadiusToken = %d, %v; want 8, nil", amount, err)
	}
	if got := w.calls.Load(); got != 1 {
		t.Fatalf("wallet Receive calls = %d, want 1", got)
	}
	// The in-flight mark is released once the outcome is consumed, so it does
	// not leak and refuse later, unrelated redemptions.
	m.receiveInFlightMu.Lock()
	inFlight := len(m.receiveInFlight)
	m.receiveInFlightMu.Unlock()
	if inFlight != 0 {
		t.Fatalf("in-flight marks leaked: %d", inFlight)
	}
}

func TestRedeemRadiusTokenReceiveFailure(t *testing.T) {
	w := &scriptedReceiveWallet{outcomes: []receiveResult{{err: errors.New("token already spent")}}}
	m := &Merchant{tollwallet: w}
	if _, err := m.RedeemRadiusToken("cashuBnote"); err == nil {
		t.Fatal("a spent note was redeemed")
	}
}

// Two concurrent redemptions of ONE note must not both reach the mint: the
// second is refused locally while the first is still in flight.
func TestRedeemRadiusTokenRefusesConcurrentDuplicate(t *testing.T) {
	w := &scriptedReceiveWallet{
		started:  make(chan struct{}),
		release:  make(chan struct{}),
		outcomes: []receiveResult{{amount: 8}},
	}
	m := &Merchant{tollwallet: w}

	var wg sync.WaitGroup
	wg.Add(1)
	var firstErr error
	go func() {
		defer wg.Done()
		_, firstErr = m.RedeemRadiusToken("cashuBnote")
	}()
	<-w.started

	if _, err := m.RedeemRadiusToken("cashuBnote"); err == nil {
		t.Fatal("a concurrent duplicate of an in-flight note was not refused")
	}
	close(w.release)
	wg.Wait()
	if firstErr != nil {
		t.Fatalf("the in-flight redemption failed: %v", firstErr)
	}
	if got := w.calls.Load(); got != 1 {
		t.Fatalf("wallet Receive calls = %d, want exactly 1 (the duplicate must not reach the mint)", got)
	}
}
