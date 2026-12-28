package fips_exit

// Payment on the purchase path.
//
// The listener previously granted an entitlement from a signed claim alone:
// PurchaseConfig.MintURL was written into the advertised price_per_step tag and
// never read back, so an endpoint that published a price took nothing. These
// tests pin the opposite: without a token that the injected verifier accepts,
// no grant is issued and nothing is persisted.
//
// The verifier is injected rather than imported for the same reason
// ObservedSource is: the wallet that can move money is owned by whoever
// constructed the service, and a listener must not be able to invent a payment.
// It also keeps fips_exit free of a dependency on tollwallet.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// stubVerifier records what it was asked and answers with the configured error.
type stubVerifier struct {
	err      error
	calls    int
	gotToken string
	gotMint  string
	gotPrice uint64
}

func (v *stubVerifier) VerifyPayment(token, mintURL string, priceSats uint64) error {
	v.calls++
	v.gotToken, v.gotMint, v.gotPrice = token, mintURL, priceSats
	return v.err
}

func paymentTestService(t *testing.T, v PaymentVerifier) (*PurchaseService, Claim, *memStore) {
	t.Helper()
	now := time.Unix(1_800_000_000, 0)
	store := &memStore{}
	clientsStore := &memStore{}
	claim, source, _ := redeemFixture(t, now)

	svc := NewPurchaseService(PurchaseConfig{
		Now:          func() time.Time { return now },
		PriceSats:    2,
		Mode:         BillingBytes,
		ExitKey:      claim.Challenge.ExitKey,
		MintURL:      "https://mint.example",
		Store:        store,
		ClientsStore: clientsStore,
		Cache:        NewNonceCache(8, now),
		Payment:      v,
		ObservedSource: func(*http.Request) (string, error) {
			return source.String(), nil
		},
	})
	return svc, claim, clientsStore
}

func postPurchase(t *testing.T, svc *PurchaseService, req PurchaseRequest) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body))))
	return rec
}

// A request with no token is refused, and nothing reaches the daemon.
func TestPurchaseRefusesWhenNoTokenIsPresented(t *testing.T) {
	v := &stubVerifier{}
	svc, claim, clients := paymentTestService(t, v)

	rec := postPurchase(t, svc, PurchaseRequest{Claim: claim})

	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d (%s), want 402", rec.Code, rec.Body.String())
	}
	if len(clients.data) != 0 {
		t.Fatalf("a refusal persisted a clients file: %q", clients.data)
	}
	if v.calls != 0 {
		t.Fatalf("verifier called %d times for an empty token, want 0", v.calls)
	}
}

// A token the verifier rejects is refused, and nothing reaches the daemon.
func TestPurchaseRefusesWhenPaymentCannotBeVerified(t *testing.T) {
	v := &stubVerifier{err: ErrPaymentUnverified}
	svc, claim, clients := paymentTestService(t, v)

	rec := postPurchase(t, svc, PurchaseRequest{Claim: claim, Token: "cashuBnotarealtoken"})

	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d (%s), want 402", rec.Code, rec.Body.String())
	}
	if len(clients.data) != 0 {
		t.Fatalf("a refused payment persisted a clients file: %q", clients.data)
	}
	if v.calls != 1 {
		t.Fatalf("verifier called %d times, want 1", v.calls)
	}
	if v.gotToken != "cashuBnotarealtoken" {
		t.Fatalf("verifier saw token %q", v.gotToken)
	}
	if v.gotMint != "https://mint.example" {
		t.Fatalf("verifier saw mint %q, want the configured MintURL", v.gotMint)
	}
	if v.gotPrice != 2 {
		t.Fatalf("verifier saw price %d, want the challenge's 2 sat", v.gotPrice)
	}
}

// A mint that cannot be reached is a refusal, never a grant. This is the case
// that matters: an error must not be read as "paid".
func TestPurchaseTreatsMintUnreachableAsRefusal(t *testing.T) {
	v := &stubVerifier{err: errors.New("dial tcp: connection refused")}
	svc, claim, clients := paymentTestService(t, v)

	rec := postPurchase(t, svc, PurchaseRequest{Claim: claim, Token: "cashuBanything"})

	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d (%s), want 402 -- an unreachable mint must not grant", rec.Code, rec.Body.String())
	}
	if len(clients.data) != 0 {
		t.Fatalf("an unreachable mint persisted a clients file: %q", clients.data)
	}
}

// The claim is checked before money is touched: a claim that does not belong to
// this peer must not reach the verifier at all, so a forged claim cannot be used
// to probe whether a mint is up.
func TestPurchaseVerifiesTheClaimBeforeTouchingPayment(t *testing.T) {
	v := &stubVerifier{}
	svc, claim, _ := paymentTestService(t, v)

	// Corrupt the signature so the binding check fails.
	claim.Sig = strings.Repeat("00", 64)
	rec := postPurchase(t, svc, PurchaseRequest{Claim: claim, Token: "cashuBanything"})

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if v.calls != 0 {
		t.Fatalf("verifier was called %d times for an invalid claim, want 0", v.calls)
	}
}

// A verified payment still grants, and the grant reaches the daemon.
func TestPurchaseGrantsAfterPaymentVerifies(t *testing.T) {
	v := &stubVerifier{}
	svc, claim, clients := paymentTestService(t, v)

	rec := postPurchase(t, svc, PurchaseRequest{Claim: claim, Token: "cashuBgoodtoken"})

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if v.calls != 1 {
		t.Fatalf("verifier called %d times, want 1", v.calls)
	}
	if len(clients.data) == 0 {
		t.Fatal("a paid purchase did not render a clients file, so the grant never reaches fips-exitd")
	}
}

// A service with no verifier must fail closed rather than grant for free. This
// is the regression guard for the original defect: the zero value of the new
// field must not mean "skip payment".
func TestPurchaseWithoutAVerifierRefusesInsteadOfGranting(t *testing.T) {
	svc, claim, clients := paymentTestService(t, nil)

	rec := postPurchase(t, svc, PurchaseRequest{Claim: claim, Token: "cashuBanything"})

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500 unconfigured -- an unconfigured exit must not sell", rec.Code, rec.Body.String())
	}
	if len(clients.data) != 0 {
		t.Fatalf("an unconfigured exit persisted a clients file: %q", clients.data)
	}
}
