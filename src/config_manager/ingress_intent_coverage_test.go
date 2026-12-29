package config_manager

import (
	"strings"
	"testing"
)

// Coverage-driven assertions for the intent emitter and the remaining rail
// branches. They close the uncovered paths in ingress_intent.go so the
// package-level floor reflects the new code, not just the schema.

// TestIngressRailsRefuseALoopbackTarget: a resolved target on 127.0.0.1 is a
// router-local service, not one to publish.
func TestIngressRailsRefuseALoopbackTarget(t *testing.T) {
	err := CheckIngressRails(IngressRailsInput{
		Intent: ingressTestIntent(),
		Target: IngressTarget{Address: "127.0.0.1", Port: 8096, Resolved: true},
	})
	if err == nil {
		t.Fatal("a loopback target must be refused")
	}
	if !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("refusal %v must name loopback", err)
	}
}

// TestIngressRailsRefuseAnUnparsableTarget: a "resolved" address that is not an
// address is refused rather than passed to the port checks.
func TestIngressRailsRefuseAnUnparsableTarget(t *testing.T) {
	err := CheckIngressRails(IngressRailsInput{
		Intent: ingressTestIntent(),
		Target: IngressTarget{Address: "not an address", Port: 8096, Resolved: true},
	})
	if err == nil {
		t.Fatal("a non-address target must be refused")
	}
	if !strings.Contains(err.Error(), "not an address") {
		t.Fatalf("refusal %v must say the target is not an address", err)
	}
}

// TestIngressRailsRefuseASharedInternalListener: a target port that is already
// answered by a router surface is refused by owner, even when the external
// port is free.
func TestIngressRailsRefuseASharedInternalListener(t *testing.T) {
	err := CheckIngressRails(IngressRailsInput{
		Intent: ingressTestIntent(),
		Target: IngressTarget{Address: "192.168.1.50", Port: 8443, Resolved: true},
		Bound:  []IngressBoundListener{{Owner: "uhttpd.admin", Port: 8443}},
	})
	if err == nil {
		t.Fatal("a target sharing the admin listener must be refused")
	}
	if !strings.Contains(err.Error(), "uhttpd.admin") {
		t.Fatalf("refusal %v must name the listener owner", err)
	}
}

// TestIngressRailsRefuseAnUnresolvedTargetAssertion: the unresolved branch is
// explicit, so a caller that forgets Resolved cannot slip past it.
func TestIngressRailsRefuseAnUnresolvedTargetAssertion(t *testing.T) {
	err := CheckIngressRails(IngressRailsInput{
		Intent: ingressTestIntent(),
		Target: IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: false},
	})
	if err == nil {
		t.Fatal("an unresolved target must be refused")
	}
	if !strings.Contains(err.Error(), "resolve") {
		t.Fatalf("refusal %v must say the target did not resolve", err)
	}
}

// TestIngressRailsRefuseADisabledIntentBeforeTarget: a disabled intent is
// refused by the rails even when the target is safe.
func TestIngressRailsRefuseADisabledIntentBeforeTarget(t *testing.T) {
	err := CheckIngressRails(IngressRailsInput{
		Intent: IngressConfig{},
		Target: IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true},
	})
	if err == nil || !strings.Contains(err.Error(), "enabled") {
		t.Fatalf("CheckIngressRails(disabled) = %v, want an error naming enabled", err)
	}
}

// TestBuildIngressIntentRefusesDisabledAndUnresolved: the emitter validates
// first, so a caller that skipped the rails still cannot get an intent.
func TestBuildIngressIntentRefusesDisabledAndUnresolved(t *testing.T) {
	if _, err := BuildIngressIntent(IngressConfig{}, IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true}); err == nil {
		t.Fatal("BuildIngressIntent(disabled) = nil, want a refusal")
	}
	if _, err := BuildIngressIntent(ingressTestIntent(), IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: false}); err == nil {
		t.Fatal("BuildIngressIntent(unresolved) = nil, want a refusal")
	}
}

// TestMarshalIngressIntentIsOneJsonObject: the emitted plan is a JSON object
// carrying the recheck notice.
func TestMarshalIngressIntentIsOneJsonObject(t *testing.T) {
	intent, err := BuildIngressIntent(ingressTestIntent(), IngressTarget{Address: "192.168.1.50", Port: 8096, Resolved: true})
	if err != nil {
		t.Fatalf("BuildIngressIntent: %v", err)
	}
	data, err := MarshalIngressIntent(intent)
	if err != nil {
		t.Fatalf("MarshalIngressIntent: %v", err)
	}
	if !strings.Contains(string(data), `"recheck"`) || !strings.Contains(string(data), `"hostname": "home.example.com"`) {
		t.Fatalf("marshalled intent = %s", data)
	}
}

// TestParseIngressAddrAcceptsCidrAndBare: the two spellings the reachability
// classifier accepts, and the refusal for an empty value.
func TestParseIngressAddrAcceptsCidrAndBare(t *testing.T) {
	if addr, ok := parseIngressAddr("192.168.1.50/24"); !ok || addr.String() != "192.168.1.50" {
		t.Fatalf("parseIngressAddr(cidr) = %v, %v", addr, ok)
	}
	if addr, ok := parseIngressAddr("192.168.1.50"); !ok || addr.String() != "192.168.1.50" {
		t.Fatalf("parseIngressAddr(bare) = %v, %v", addr, ok)
	}
	if _, ok := parseIngressAddr(""); ok {
		t.Fatal("parseIngressAddr(empty) = ok, want false")
	}
}
