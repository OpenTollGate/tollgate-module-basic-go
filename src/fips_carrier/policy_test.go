package fips_carrier

import (
	"errors"
	"strings"
	"testing"
)

func feasibleStatus() ActivationStatus {
	return EvaluateActivation(activationTransport(), activationConfig(), allCarrierCapabilities())
}

func TestListenerAndFirewallPolicyAreUnavailableUntilFeasible(t *testing.T) {
	inactive := EvaluateActivation(activationTransport(), activationConfig(), allCarrierCapabilities())
	inactive.Feasible = false
	inactive.EffectiveCarrier = false

	if _, err := ListenerPlanFor(activationConfig(), inactive); !errors.Is(err, ErrInactive) {
		t.Fatalf("listener plan error = %v, want ErrInactive", err)
	}
	script, err := RenderFirewallPolicy(activationConfig(), inactive)
	if !errors.Is(err, ErrInactive) || script != "" {
		t.Fatalf("inactive firewall render = %q, %v; want empty + ErrInactive", script, err)
	}
}

func TestListenerAndFirewallPolicyBindOnlyExplicitCarrier(t *testing.T) {
	cfg := activationConfig()
	status := feasibleStatus()
	plan, err := ListenerPlanFor(cfg, status)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Role != RoleClient || plan.Interface != "wan-a" || plan.BindAddress != "192.0.2.10" || plan.Port != 41000 {
		t.Fatalf("unexpected listener plan: %#v", plan)
	}
	script, err := RenderFirewallPolicy(cfg, status)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Default-deny",
		`iifname "wan-a"`,
		"udp dport 41000",
		"comment \"tollgate-fips-carrier\"",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("firewall policy missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "0.0.0.0") || strings.Contains(script, "iifname \"\"") {
		t.Fatalf("policy must not admit wildcard interface:\n%s", script)
	}
}

func TestPolicyRejectsInjectionAndUnsafeInterfaceNames(t *testing.T) {
	cfg := activationConfig()
	status := feasibleStatus()
	for _, name := range []string{"", "wan0;accept", "wan 0", strings.Repeat("a", 16)} {
		cfg.Interface = name
		if _, err := RenderFirewallPolicy(cfg, status); err == nil {
			t.Fatalf("unsafe interface %q accepted", name)
		}
		if _, err := ListenerPlanFor(cfg, status); err == nil {
			t.Fatalf("unsafe interface %q accepted for listener", name)
		}
	}
}
