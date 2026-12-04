package merchant

import (
	"strings"
	"sync"
	"testing"
)

// stubAdmission is a test policy. It exists so the seam can be exercised
// without any probe, network or clock.
type stubAdmission struct {
	allow  bool
	reason string
	calls  int
	mu     sync.Mutex
}

func (s *stubAdmission) AdmitSale() (bool, string) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	return s.allow, s.reason
}

// A Merchant that was never given a policy keeps its previous behaviour: this
// router has not opted into measuring its uplink, so purchasing is unchanged.
// That is what lets the seam ship without breaking every existing deployment.
func TestSaleRefusedWithoutPolicyKeepsExistingBehaviour(t *testing.T) {
	m := &Merchant{}
	if m.saleAdmissionConfigured() {
		t.Fatal("merchant reported a policy it was never given")
	}
	refused, reason := m.saleRefused()
	if refused {
		t.Fatalf("unconfigured merchant refused a sale (%s)", reason)
	}
}

// Once a policy IS installed, a denial refuses the sale. Installing the seam is
// opting in, and opting in means the measurement is mandatory.
func TestSaleRefusedOncePolicyInstalled(t *testing.T) {
	m := &Merchant{}
	m.SetSaleAdmission(&stubAdmission{allow: false, reason: ReasonNotCarrying})
	if !m.saleAdmissionConfigured() {
		t.Fatal("installed policy not reported")
	}
	refused, reason := m.saleRefused()
	if !refused {
		t.Fatal("installed denying policy allowed a sale")
	}
	if reason != ReasonNotCarrying {
		t.Fatalf("reason = %q", reason)
	}
}

func TestSaleRefusedFollowsPolicy(t *testing.T) {
	m := &Merchant{}
	p := &stubAdmission{allow: true}
	m.SetSaleAdmission(p)
	if refused, _ := m.saleRefused(); refused {
		t.Fatal("allowing policy was ignored")
	}

	m.SetSaleAdmission(&stubAdmission{allow: false, reason: ReasonNotCarrying})
	refused, reason := m.saleRefused()
	if !refused {
		t.Fatal("denying policy allowed a sale")
	}
	if reason != ReasonNotCarrying {
		t.Fatalf("reason = %q", reason)
	}
}

// A policy that denies without a reason is still a denial, and must not read
// as permission downstream.
func TestSaleRefusedWithEmptyReasonStillRefuses(t *testing.T) {
	m := &Merchant{}
	m.SetSaleAdmission(&stubAdmission{allow: false, reason: ""})
	refused, reason := m.saleRefused()
	if !refused {
		t.Fatal("empty reason read as permission")
	}
	if reason == "" {
		t.Fatal("empty reason propagated")
	}
}

// Clearing the policy returns the merchant to its previous behaviour, not to a
// state where a stale denial lingers.
func TestSaleAdmissionCanBeCleared(t *testing.T) {
	m := &Merchant{}
	m.SetSaleAdmission(&stubAdmission{allow: true})
	if refused, _ := m.saleRefused(); refused {
		t.Fatal("allowing policy ignored")
	}
	m.SetSaleAdmission(nil)
	if m.saleAdmissionConfigured() {
		t.Fatal("cleared policy still reported as configured")
	}
	if refused, _ := m.saleRefused(); refused {
		t.Fatal("cleared policy refused a sale")
	}
}

// A notice is an output: every refusal reason must have one, and an allowed
// sale must have none to say.
func TestRefusalNoticeCoversEveryReason(t *testing.T) {
	for _, reason := range []string{
		ReasonNotCarrying, ReasonStale, ReasonUnknown,
		ReasonConflicting, ReasonUnconfigured, ReasonPurchaseUnknown,
	} {
		code, msg := refusalNotice(reason)
		if code == "" || msg == "" {
			t.Fatalf("reason %q has no notice: %q / %q", reason, code, msg)
		}
		// A notice must describe a pause or refusal, never a success.
		if !strings.Contains(strings.ToLower(msg), "pause") && !strings.Contains(strings.ToLower(msg), "refus") {
			t.Fatalf("reason %q has a non-refusal message: %q", reason, msg)
		}
	}
	// An unknown reason still produces something usable rather than silence.
	code, msg := refusalNotice("some-future-reason")
	if code == "" || msg == "" {
		t.Fatal("unknown reason produced no notice")
	}
}

// The log line must name the refusal and must not claim a notice was sent.
func TestDescribeRefusalDoesNotClaimDelivery(t *testing.T) {
	got := describeRefusal(ReasonNotCarrying)
	if !strings.Contains(got, "upstream-not-carrying") {
		t.Fatalf("describeRefusal = %q", got)
	}
	for _, claim := range []string{"notified", "sent", "told"} {
		if strings.Contains(got, claim) {
			t.Fatalf("log line claims delivery: %q", got)
		}
	}
}

// The seam must be safe to swap while requests are in flight.
func TestSaleAdmissionConcurrentSwap(t *testing.T) {
	m := &Merchant{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for n := 0; n < 100; n++ {
				m.SetSaleAdmission(&stubAdmission{allow: i%2 == 0})
				refused, reason := m.saleRefused()
				if !refused && reason != "" {
					t.Errorf("allowed sale carried reason %q", reason)
				}
			}
		}(i)
	}
	wg.Wait()
}
