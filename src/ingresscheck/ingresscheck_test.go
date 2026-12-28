package ingresscheck

import (
	"strings"
	"testing"
)

// TestDiagnoseClassification pins the whole decision table. Each case is one
// uplink situation the router can actually be in, and the state it must report.
//
// The order of the checks is the contract:
//
//  1. a completed probe that reached the router is the ONLY thing that may
//     report a direct state (direct_v4 / direct_v6);
//  2. a completed probe that did not reach it is inbound_blocked;
//  3. with no probe, a carrier-grade/private WAN address whose echo differs is
//     cgnat (the name resolves, nothing can connect);
//  4. with no probe and no global address at all, it is no_global_address;
//  5. with no probe but a global address, it is inbound_unverified — never a
//     direct state.
func TestDiagnoseClassification(t *testing.T) {
	cases := []struct {
		name string
		obs  Observation
		want State
	}{
		{
			name: "global v6, probe reached",
			obs: Observation{
				WANIPv6: "2606:4700:4700::1111", EchoIPv6: "2606:4700:4700::1111",
				ProbeCompleted: true, ProbeReached: true,
			},
			want: StateDirectV6,
		},
		{
			name: "global v4, probe reached",
			obs: Observation{
				WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34",
				ProbeCompleted: true, ProbeReached: true,
			},
			want: StateDirectV4,
		},
		{
			name: "global v6 preferred over v4 when both are direct",
			obs: Observation{
				WANIPv6: "2606:4700:4700::1111", EchoIPv6: "2606:4700:4700::1111",
				WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34",
				ProbeCompleted: true, ProbeReached: true,
			},
			want: StateDirectV6,
		},
		{
			name: "global address but probe failed",
			obs: Observation{
				WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34",
				ProbeCompleted: true, ProbeReached: false,
			},
			want: StateInboundBlocked,
		},
		{
			name: "probe failure outranks a plausible address",
			obs: Observation{
				WANIPv6: "2606:4700:4700::1111", EchoIPv6: "2606:4700:4700::1111",
				ProbeCompleted: true, ProbeReached: false,
			},
			want: StateInboundBlocked,
		},
		{
			name: "carrier-grade NAT: private WAN address, different public echo",
			obs: Observation{
				WANIPv4: "100.64.3.9", EchoIPv4: "151.101.1.140",
			},
			want: StateCGNAT,
		},
		{
			name: "private WAN address behind a NAT with a different public echo",
			obs: Observation{
				WANIPv4: "192.168.1.2", EchoIPv4: "151.101.1.140",
			},
			want: StateCGNAT,
		},
		{
			// Dual-stack: the v4 side is carrier-grade, but the router holds a
			// global v6 that could carry inbound traffic. Saying "cgnat, no
			// inbound connection can reach it" would be false — the router has
			// a reachable family. This is the same defect class as reporting a
			// documentation address as global: a confident wrong answer where
			// the honest one is "not yet verified".
			name: "carrier-grade v4 with a global v6 — not cgnat, the v6 can carry inbound",
			obs: Observation{
				WANIPv4: "100.64.3.9", EchoIPv4: "151.101.1.140",
				WANIPv6: "2606:4700:4700::1111", EchoIPv6: "2606:4700:4700::1111",
			},
			want: StateInboundUnverified,
		},
		{
			// The mirror: global v4, carrier-grade v6. Same rule.
			name: "carrier-grade v6 with a global v4 — not cgnat",
			obs: Observation{
				WANIPv4: "151.101.1.140", EchoIPv4: "151.101.1.140",
				WANIPv6: "64:ff9b::1.2.3.4", EchoIPv6: "2606:4700:4700::1111",
			},
			want: StateInboundUnverified,
		},
		{
			// No global address on either family, so the CGNAT verdict stands.
			name: "carrier-grade on both families — cgnat",
			obs: Observation{
				WANIPv4: "100.64.3.9", EchoIPv4: "151.101.1.140",
				WANIPv6: "fd00::1", EchoIPv6: "2606:4700:4700::1111",
			},
			want: StateCGNAT,
		},
		{
			name: "only link-local and ULA addresses",
			obs: Observation{
				WANIPv4: "169.254.10.1", WANIPv6: "fd00::1",
			},
			want: StateNoGlobalAddress,
		},
		{
			name: "nothing known at all",
			obs:  Observation{},
			want: StateNoGlobalAddress,
		},
		{
			name: "global address, no probe yet",
			obs: Observation{
				WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34",
			},
			want: StateInboundUnverified,
		},
		{
			name: "global address, echo not consulted",
			obs: Observation{
				WANIPv6: "2606:4700:4700::1111",
			},
			want: StateInboundUnverified,
		},
		{
			name: "unparseable WAN address is unknown, not a guess",
			obs: Observation{
				WANIPv4: "not-an-address", EchoIPv4: "93.184.216.34",
			},
			want: StateUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Diagnose(tc.obs)
			if got.State != tc.want {
				t.Fatalf("Diagnose(%+v).State = %q, want %q", tc.obs, got.State, tc.want)
			}
			if got.State == "" {
				t.Fatal("State must never be empty")
			}
		})
	}
}

// The single most important behavioural promise of this package: an address
// that merely LOOKS global is not evidence of reachability. Only a completed
// probe that reached the router may produce a state a UI is allowed to render
// as reachable.
func TestUnverifiedIsNeverReachable(t *testing.T) {
	cases := []Observation{
		{WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34"},
		{WANIPv6: "2606:4700:4700::1111", EchoIPv6: "2606:4700:4700::1111"},
		{WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34", ProbeCompleted: true, ProbeReached: false},
		{WANIPv4: "100.64.3.9", EchoIPv4: "151.101.1.140"},
		{},
	}
	for _, obs := range cases {
		got := Diagnose(obs)
		if got.Reachable {
			t.Errorf("Diagnose(%+v).Reachable = true, want false — only a completed, successful probe may say reachable", obs)
		}
	}
}

func TestReachableRequiresProbeAndDirectState(t *testing.T) {
	got := Diagnose(Observation{
		WANIPv6: "2606:4700:4700::1111", EchoIPv6: "2606:4700:4700::1111",
		ProbeCompleted: true, ProbeReached: true,
	})
	if !got.Reachable {
		t.Fatalf("a completed successful probe on a direct address must be Reachable, got %+v", got)
	}
}

// Every state must carry a human-readable reason. A bare enum is not a report,
// and an operator cannot act on one.
func TestEveryStateCarriesAReason(t *testing.T) {
	all := []Observation{
		{WANIPv6: "2606:4700:4700::1111", EchoIPv6: "2606:4700:4700::1111", ProbeCompleted: true, ProbeReached: true},
		{WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34", ProbeCompleted: true, ProbeReached: true},
		{WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34", ProbeCompleted: true, ProbeReached: false},
		{WANIPv4: "100.64.3.9", EchoIPv4: "151.101.1.140"},
		{WANIPv4: "169.254.10.1"},
		{WANIPv4: "93.184.216.34"},
		{WANIPv4: "not-an-address"},
	}
	for _, obs := range all {
		got := Diagnose(obs)
		if strings.TrimSpace(got.Reason) == "" {
			t.Errorf("Diagnose(%+v) has state %q but no reason", obs, got.State)
		}
	}
}

// A CGNAT verdict must name the carrier-grade range in the reason, because the
// operator's next action (ask the ISP for a public address) depends on knowing
// it is the carrier, not their own router, doing the NAT.
func TestCGNATReasonNamesTheCarrier(t *testing.T) {
	got := Diagnose(Observation{WANIPv4: "100.64.3.9", EchoIPv4: "151.101.1.140"})
	if !strings.Contains(got.Reason, "carrier") && !strings.Contains(got.Reason, "CGNAT") {
		t.Fatalf("CGNAT reason should name the carrier-grade range, got %q", got.Reason)
	}
	if !strings.Contains(got.Reason, "100.64.3.9") {
		t.Fatalf("CGNAT reason should name the observed WAN address, got %q", got.Reason)
	}
}
