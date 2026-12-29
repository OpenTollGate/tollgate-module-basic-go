package merchant

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func TestAllocatePayoutSafety(t *testing.T) {
	for _, total := range []uint64{1, 101, 1<<53 + 1, math.MaxUint64} {
		rs := []payoutRecipient{{factor: 0}, {factor: .07}, {factor: .07}, {factor: .07}}
		if !allocatePayoutAmounts(rs, total) {
			t.Fatalf("total %d rejected", total)
		}
		left := total
		for _, r := range rs {
			if r.amount > left {
				t.Fatal("overallocated")
			}
			left -= r.amount
		}
		if left != 0 || rs[0].amount != 0 {
			t.Fatalf("total=%d remainder=%d zero=%d", total, left, rs[0].amount)
		}
	}
	for _, factor := range []float64{-1, math.NaN(), math.Inf(1), 1.1} {
		if allocatePayoutAmounts([]payoutRecipient{{factor: factor}}, 100) {
			t.Fatalf("accepted %v", factor)
		}
	}
	rs := []payoutRecipient{{factor: .79, isOwner: true}, {factor: .07}}
	if !allocatePayoutAmounts(rs, 100) || rs[0].amount != 79 || rs[1].amount != 7 {
		t.Fatalf("missing developer redistributed: %+v", rs)
	}
	if allocatePayoutAmounts([]payoutRecipient{{factor: .5, isOwner: true}, {factor: .5}}, 1) {
		t.Fatal("rounded allocation exceeds balance")
	}
}

func TestProcessPayoutRouting(t *testing.T) {
	for _, tc := range []struct {
		name                                  string
		owner, missingDev, failProbe, failPay string
		balance                               uint64
		want                                  []string
	}{
		{name: "unset", balance: 101, want: []string{"dev:101"}},
		{name: "blank", owner: " ", balance: 101, want: []string{"dev:101"}},
		{name: "configured", owner: "owner", balance: 100, want: []string{"owner:79", "dev:7"}},
		{name: "missing developer", owner: "owner", missingDev: "yes", balance: 100, want: []string{"owner:79"}},
		{name: "owner unreachable", owner: "owner", failProbe: "owner", balance: 100},
		{name: "owner failed", owner: "owner", failPay: "owner", balance: 100, want: []string{"owner:79"}},
		{name: "developer unreachable", owner: "owner", failProbe: "dev", balance: 100, want: []string{"owner:79"}},
		{name: "below threshold", balance: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids := &config_manager.IdentitiesConfig{}
			if tc.owner != "" {
				ids.PublicIdentities = append(ids.PublicIdentities, config_manager.PublicIdentity{Name: "owner", LightningAddress: tc.owner})
			}
			if tc.missingDev == "" {
				ids.PublicIdentities = append(ids.PublicIdentities, config_manager.PublicIdentity{Name: "dev", LightningAddress: "dev"})
			}
			m := &Merchant{config: &config_manager.Config{ProfitShare: []config_manager.ProfitShareConfig{{Identity: "owner", Factor: .79}, {Identity: "dev", Factor: .07}}}}
			var got []string
			m.processPayoutWith(config_manager.MintConfig{MinPayoutAmount: 10}, tc.balance, ids,
				func(addr string, n uint64) (string, error) {
					if addr == tc.failProbe {
						return "", errors.New("offline")
					}
					return "invoice", nil
				},
				func(_ config_manager.MintConfig, n uint64, addr string) error {
					got = append(got, fmt.Sprintf("%s:%d", addr, n))
					if addr == tc.failPay {
						return errors.New("failed")
					}
					return nil
				})
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}
