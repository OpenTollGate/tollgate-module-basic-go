package uplink

import (
	"context"
	"testing"
	"time"
)

func TestPolicyRejectsUnselectedPath(t *testing.T) {
	now := time.Now()
	for _, path := range []string{"", "router-wan", "other-customer-path"} {
		t.Run(path, func(t *testing.T) {
			e := withEntitlement(baseEnvelope(now))
			e.PathID = path
			p := newTestPolicy(t, stubSource{env: e}, now)
			if p.AllowSale(context.Background()).Sell {
				t.Fatal("evidence for unselected path authorized sale")
			}
		})
	}
}
