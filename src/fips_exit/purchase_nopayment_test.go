package fips_exit

// This test pins a fact about this listener that is easy to mistake for a bug
// and equally easy to "fix" by accident: it grants access without taking
// payment. It exists so whichever way the owners settle the question -- wire
// payment here, or declare this listener admission-only -- the decision has to
// be deliberate, because this test fails the moment the behaviour changes.
//
// If payment is added to this path, delete this test in the same commit that
// updates the header on PurchaseService, and say so in the commit message. A
// silent change of this behaviour is what the test is for.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestPurchaseGrantsAccessWithoutPayment characterises the current behaviour:
// a caller who proves possession of a key deriving the observed tunnel address
// receives an entitlement, and nothing in the exchange involves money.
//
// It reuses redeemFixture, so the claim it sends is a real one -- signed by the
// key that owns the observed address, over terms the exit itself issued. The
// only thing absent from the request is payment: PurchaseRequest has no field
// for one.
//
// The name states what happens, not what should happen. See the header comment.
func TestPurchaseGrantsAccessWithoutPayment(t *testing.T) {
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
		ObservedSource: func(*http.Request) (string, error) {
			return source.String(), nil
		},
	})

	// A purchase carrying a valid claim and nothing of value. No token, no
	// proof, no preimage: there is no field in which to send one.
	body, _ := json.Marshal(PurchaseRequest{Claim: claim})
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body))))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200 -- if payment is now required, "+
			"delete this test and update the PurchaseService header", rec.Code, rec.Body.String())
	}

	var reply struct {
		Kind      int    `json:"kind"`
		Allotment uint64 `json:"allotment"`
		Metric    string `json:"metric"`
		Device    string `json:"device-identifier"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatalf("reply is not JSON: %v", err)
	}
	if reply.Kind != 1022 {
		t.Fatalf("kind = %d, want 1022", reply.Kind)
	}
	if reply.Allotment == 0 {
		t.Fatalf("granted zero bytes: %s", rec.Body.String())
	}
	if reply.Device != source.String() {
		t.Fatalf("device = %q, want the observed source %s", reply.Device, source)
	}

	// The grant reached the state the daemon reads, which is what makes this a
	// free entitlement rather than merely a free HTTP response.
	if len(clientsStore.data) == 0 {
		t.Fatal("no clients file was rendered, so the grant would never reach fips-exitd")
	}
	if !strings.Contains(string(clientsStore.data), source.String()) {
		t.Fatalf("clients file %q does not name the buyer's address %s", clientsStore.data, source)
	}

	t.Logf("granted %d %s to %s with no payment of any kind",
		reply.Allotment, reply.Metric, reply.Device)
}
