package uplink

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestEntitlementValidatorFailureDeniesSale(t *testing.T) {
	now := time.Now()
	for _, reason := range []string{"expired", "exhausted", "authority unavailable"} {
		t.Run(reason, func(t *testing.T) {
			p := newTestPolicy(t, stubSource{env: withEntitlement(baseEnvelope(now))}, now)
			called := false
			p.CheckEntitlement = func(_ context.Context, e Envelope, at time.Time) error {
				called = true
				if e.PathID != p.ExpectedPathID || !at.Equal(now) {
					t.Fatal("validator received wrong context")
				}
				return errors.New(reason)
			}
			if p.AllowSale(context.Background()).Sell || !called {
				t.Fatal("validator refusal not enforced")
			}
		})
	}
}

func TestUnverifiedEntitlementCannotAuthorizeSale(t *testing.T) {
	now := time.Now()
	p := newTestPolicy(t, stubSource{env: withEntitlement(baseEnvelope(now))}, now)
	// A JSON object alone provides no authoritative entitlement validation.
	p.CheckEntitlement = nil
	if p.AllowSale(context.Background()).Sell {
		t.Fatal("unverified entitlement authorized sale")
	}
}
