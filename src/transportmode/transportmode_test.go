package transportmode

import (
	"strings"
	"testing"
)

func TestDefaultModeIsFailoverWithoutOptionalCapabilities(t *testing.T) {
	plan, err := PlanFor("", Options{}, Capabilities{DirectPath: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Mode != ModeFailover || !plan.Feasible || plan.ApplyMPTCP || plan.ApplyFIPS || plan.ApplyUDPCarrier {
		t.Fatalf("unexpected baseline plan: %+v", plan)
	}
	if len(plan.Warnings) == 0 {
		t.Fatal("failover must explain it does not aggregate bandwidth")
	}
}

func TestOptionalModesFallBackWhenCapabilitiesMissing(t *testing.T) {
	cases := []struct {
		mode string
		opts Options
	}{
		{ModeMPTCP, Options{}},
		{ModeFIPS, Options{}},
		{ModeMPTCPFIPS, Options{FIPSUnderlay: UnderlayMPTCPUDPCarrier}},
	}
	for _, tc := range cases {
		plan, err := PlanFor(tc.mode, tc.opts, Capabilities{DirectPath: true})
		if err != nil {
			t.Fatalf("%s validate: %v", tc.mode, err)
		}
		if plan.Mode != ModeFailover || plan.Feasible {
			t.Errorf("%s without capabilities must fall back, got %+v", tc.mode, plan)
		}
		if !strings.Contains(plan.Reason, "not feasible") {
			t.Errorf("%s reason lacks missing capability detail: %q", tc.mode, plan.Reason)
		}
	}
}

func TestMPTCPAndFIPSAndExperimentalComposition(t *testing.T) {
	all := Capabilities{MPTCPKernel: true, MPTCPProxy: true, FIPSDaemon: true, FIPSInterface: true, UDPOverBondCarrier: true, TUN: true, DirectPath: true}

	m, err := PlanFor(ModeMPTCP, Options{}, all)
	if err != nil || !m.Feasible || !m.ApplyMPTCP || m.ApplyFIPS || m.ApplyUDPCarrier {
		t.Fatalf("mptcp plan: %+v err=%v", m, err)
	}
	f, err := PlanFor(ModeFIPS, Options{FIPSUnderlay: UnderlayRouted}, all)
	if err != nil || !f.Feasible || f.ApplyMPTCP || !f.ApplyFIPS || f.ApplyUDPCarrier {
		t.Fatalf("fips plan: %+v err=%v", f, err)
	}
	x, err := PlanFor(ModeMPTCPFIPS, Options{FIPSUnderlay: UnderlayMPTCPUDPCarrier, FIPSScope: ScopeControlPeerOnly}, all)
	if err != nil || !x.Feasible || !x.ApplyMPTCP || !x.ApplyFIPS || !x.ApplyUDPCarrier {
		t.Fatalf("mptcp_fips plan: %+v err=%v", x, err)
	}
	joined := strings.Join(x.Warnings, " | ")
	if !strings.Contains(joined, "not standard MPTCP UDP") {
		t.Errorf("experimental warning missing: %s", joined)
	}
}

func TestValidationRejectsUnsafeCombinations(t *testing.T) {
	cases := []struct {
		mode string
		opts Options
		want string
	}{
		{"mesh-only", Options{}, "not one of"},
		{ModeMPTCPFIPS, Options{FIPSUnderlay: UnderlayRouted}, "requires fips_underlay"},
		{ModeMPTCP, Options{FIPSUnderlay: UnderlayMPTCPUDPCarrier}, "only valid"},
		{ModeFIPS, Options{MeshUnderlay: Mesh80211s}, ""}, // allowed lab-only under FIPS
		{ModeMPTCP, Options{MeshUnderlay: Mesh80211s}, "mesh_underlay"},
		{ModeFailover, Options{FIPSScope: "all-the-things"}, "fips_scope"},
	}
	for _, tc := range cases {
		err := Validate(tc.mode, tc.opts)
		if tc.want == "" {
			if err != nil {
				t.Errorf("Validate(%s, %+v) unexpected err: %v", tc.mode, tc.opts, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Validate(%s, %+v) err=%v want substring %q", tc.mode, tc.opts, err, tc.want)
		}
	}
}

func TestDirectPathWarning(t *testing.T) {
	plan, err := PlanFor(ModeFIPS, Options{}, Capabilities{FIPSDaemon: true, FIPSInterface: true, DirectPath: false})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan.Warnings, " "), "no direct-path fallback") {
		t.Fatalf("missing direct-path warning: %+v", plan.Warnings)
	}
}
