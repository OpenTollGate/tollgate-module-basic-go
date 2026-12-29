package cli

import (
	"strings"
	"testing"
)

type fakeIngress struct{ s IngressStatus }

func (f fakeIngress) IngressStatus() IngressStatus { return f.s }

// With no provider wired, the answer must be "unknown", never reachable. A
// reduced build that reports reachability it did not measure would be the worst
// possible failure for this feature.
func TestIngressWithoutProviderIsUnknownNotReachable(t *testing.T) {
	s := &CLIServer{}
	got := s.ingressStatus()
	if got.State != "unknown" {
		t.Fatalf("state = %q, want unknown", got.State)
	}
	if got.Reachable {
		t.Fatal("a build with no provider must never report reachable")
	}
	if strings.TrimSpace(got.Reason) == "" {
		t.Fatal("the unavailable case must explain itself")
	}
}

// Only a completed successful probe may be described as reachable, and the
// summary must not soften the negative states into something reassuring.
func TestIngressSummaryNeverSoftensANegativeState(t *testing.T) {
	cases := []struct {
		name      string
		in        IngressStatus
		wantSub   string
		wantNot   string
		reachable bool
	}{
		{
			name:      "direct",
			in:        IngressStatus{State: "direct_v6", Reason: "an external probe reached this router", Reachable: true},
			wantSub:   "reachable:",
			reachable: true,
		},
		{
			name:    "cgnat",
			in:      IngressStatus{State: "cgnat", Reason: "behind carrier-grade NAT"},
			wantSub: "NOT reachable",
			wantNot: "reachable:",
		},
		{
			name:    "blocked",
			in:      IngressStatus{State: "inbound_blocked", Reason: "inbound traffic is blocked"},
			wantSub: "NOT reachable",
		},
		{
			name:    "no global address",
			in:      IngressStatus{State: "no_global_address", Reason: "no global address"},
			wantSub: "NOT reachable",
		},
		{
			name:    "unverified",
			in:      IngressStatus{State: "inbound_unverified", Reason: "no external probe has confirmed it"},
			wantSub: "not yet verified",
			wantNot: "reachable:",
		},
		{
			name:    "unknown",
			in:      IngressStatus{State: "unknown", Reason: "could not be interpreted"},
			wantSub: "unknown",
			wantNot: "reachable:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ingressSummary(tc.in)
			if !strings.Contains(got, tc.wantSub) {
				t.Errorf("summary = %q, want it to contain %q", got, tc.wantSub)
			}
			if tc.wantNot != "" && strings.Contains(got, tc.wantNot) {
				t.Errorf("summary = %q, must not contain %q", got, tc.wantNot)
			}
			if tc.reachable && !tc.in.Reachable {
				t.Error("fixture inconsistent")
			}
		})
	}
}

// A direct state that arrives with reachable=false is an inconsistent input.
// It must be surfaced as a bug rather than silently presented as reachable.
func TestDirectStateWithoutReachableFlagIsReportedAsInconsistent(t *testing.T) {
	got := ingressSummary(IngressStatus{State: "direct_v4", Reason: "global address exists"})
	if strings.HasPrefix(got, "reachable:") {
		t.Fatalf("summary = %q, must not claim reachable without the flag", got)
	}
	if !strings.Contains(got, "bug") {
		t.Errorf("summary = %q, want it to flag the inconsistency", got)
	}
}

// The command is a report. It must reject attempts to use it as a
// configuration surface rather than ignoring the extra argument.
func TestIngressCommandRejectsConfigurationActions(t *testing.T) {
	s := &CLIServer{}
	resp := s.handleIngressCommand([]string{"enable"}, nil)
	if resp.Success {
		t.Fatal("ingress enable must not succeed: this surface does not configure anything")
	}
	if !strings.Contains(resp.Error, "status") {
		t.Errorf("error should point at the supported action, got %q", resp.Error)
	}
}

func TestIngressCommandWithProviderReports(t *testing.T) {
	s := &CLIServer{}
	s.SetIngressStatusProvider(fakeIngress{IngressStatus{
		State: "cgnat", Reason: "behind carrier-grade NAT: WAN 100.64.3.9, internet sees 151.101.1.140",
	}})
	resp := s.handleIngressCommand([]string{"status"}, nil)
	if !resp.Success {
		t.Fatalf("status must succeed, got %+v", resp)
	}
	if !strings.Contains(resp.Message, "NOT reachable") {
		t.Errorf("message = %q, want the negative verdict", resp.Message)
	}
}
