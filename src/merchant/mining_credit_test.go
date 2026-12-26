package merchant

import (
	"testing"
)

func TestGrantMiningCreditAppliesConfiguredMetric(t *testing.T) {
	for _, tc := range []struct {
		name      string
		metric    string
		bytes     uint64
		millis    uint64
		wantAllot uint64
	}{
		{name: "bytes", metric: "bytes", bytes: 4096, millis: 5000, wantAllot: 4096},
		{name: "milliseconds", metric: "milliseconds", bytes: 4096, millis: 5000, wantAllot: 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ndsctl := installRenewalNdsctl(t)
			m, _ := newRenewalMerchant(t, tc.metric)

			if err := m.GrantMiningCredit(renewalMAC, tc.bytes, tc.millis); err != nil {
				t.Fatalf("GrantMiningCredit: %v", err)
			}
			session, err := m.GetSession(renewalMAC)
			if err != nil {
				t.Fatalf("GetSession: %v", err)
			}
			if session.Allotment != tc.wantAllot || session.Metric != tc.metric {
				t.Fatalf("session = %+v, want metric %s allotment %d", session, tc.metric, tc.wantAllot)
			}
			if got := ndsctl.count(t, "AUTH "); got != 1 {
				t.Fatalf("ndsctl auth calls = %d, want 1 (gate must open for mining credit)", got)
			}
			// A second grant for the same metric tops up without resetting the
			// anchor or creating a duplicate session.
			startBefore := session.StartTime
			if err := m.GrantMiningCredit(renewalMAC, tc.bytes, tc.millis); err != nil {
				t.Fatalf("second GrantMiningCredit: %v", err)
			}
			after, _ := m.GetSession(renewalMAC)
			if after.Allotment != 2*tc.wantAllot || after.StartTime != startBefore {
				t.Fatalf("top-up moved anchor or lost allotment: %+v", after)
			}
		})
	}
}

func TestGrantMiningCreditZeroAndUnsupported(t *testing.T) {
	installRenewalNdsctl(t)
	m, _ := newRenewalMerchant(t, "bytes")
	if err := m.GrantMiningCredit(renewalMAC, 0, 0); err != nil {
		t.Fatalf("zero credit: %v", err)
	}
	if _, err := m.GetSession(renewalMAC); err == nil {
		t.Fatal("zero credit created a session")
	}
	var nilMerchant *Merchant
	if err := nilMerchant.GrantMiningCredit(renewalMAC, 1, 1); err == nil {
		t.Fatal("nil merchant accepted credit")
	}
	m.config.Metric = "furlongs"
	if err := m.GrantMiningCredit(renewalMAC, 1, 1); err == nil {
		t.Fatal("unsupported metric accepted credit")
	}
}
