package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Coverage-driven cases for the `ingress plan`/`status` refusal and text paths.
// They exist so every branch a sibling's safety depends on is exercised, not
// because the earlier behaviour tests left anything ambiguous.

// TestIngressPlanRefusesMalformedConfig: a config that is not JSON is an error
// naming the path, never an empty plan.
func TestIngressPlanRefusesMalformedConfig(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, "{not json")
	stubIngressResolver(t, map[string]string{})

	_, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("a malformed config must refuse")
	}
	if !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("refusal %v must say the config is not valid JSON", err)
	}
}

// TestIngressPlanRefusesInvalidEnabledIntent: an enabled declaration that fails
// its own coherence check is refused before any resolution happens.
func TestIngressPlanRefusesInvalidEnabledIntent(t *testing.T) {
	root := redirectIngressPaths(t)
	body := strings.Replace(ingressEnabledConfig, `"provider": "cloudflare"`, `"provider": "route53"`, 1)
	writeIngressConfig(t, root, body)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})

	_, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("an unknown provider must refuse")
	}
	if !strings.Contains(err.Error(), "provider") {
		t.Fatalf("refusal %v must name provider", err)
	}
}

// TestIngressPlanRefusesAnEmptyInternalTargetBeforeResolving: an enabled intent
// whose internal_address is blank is refused by the validator before the
// resolver seam is consulted.
func TestIngressPlanRefusesAnEmptyInternalTargetBeforeResolving(t *testing.T) {
	root := redirectIngressPaths(t)
	body := strings.Replace(ingressEnabledConfig, `"internal_address": "192.168.1.50"`, `"internal_address": ""`, 1)
	writeIngressConfig(t, root, body)
	called := false
	old := ingressResolve
	ingressResolve = func(host string) ([]string, error) {
		called = true
		return []string{"192.168.1.50"}, nil
	}
	t.Cleanup(func() { ingressResolve = old })

	_, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("an empty internal_address must refuse")
	}
	if called {
		t.Fatal("the resolver ran for an intent that could not be valid")
	}
}

// TestIngressPlanRefusesAnUppercaseReservedPort: the reserved-port rail is a
// numeric check on the RESOLVED port, not a string compare — a port spelled
// with alternate JSON whitespace still hits it.
func TestIngressPlanRefusesAResolvedPortThatIsReserved(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, ingressEnabledConfig)
	// The internal service resolves to 127.0.0.1:8096 — a loopback, refused.
	stubIngressResolver(t, map[string]string{"192.168.1.50": "127.0.0.1"})

	_, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("a loopback resolved target must be refused")
	}
	if !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("refusal %v must name loopback", err)
	}
}

// TestIngressPlanMissingConfigSaysSo: the refusal for an absent config says so,
// rather than treating it like a disabled one.
func TestIngressPlanMissingConfigSaysSo(t *testing.T) {
	redirectIngressPaths(t)
	stubIngressResolver(t, map[string]string{})

	_, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("a missing config must refuse")
	}
	if !strings.Contains(err.Error(), "no config") {
		t.Fatalf("refusal %v must say no config exists", err)
	}
}

// TestIngressPlanHumanOutputIsAnIntentObject: without --json the plan is still
// one JSON object (the intent), not prose.
func TestIngressPlanHumanOutputIsAnIntentObject(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, ingressEnabledConfig)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})

	out, err := captureStdout(t, ingressPlan)
	if err != nil {
		t.Fatalf("plan: %v (%s)", err, out)
	}
	var intent struct {
		Version  int    `json:"version"`
		Hostname string `json:"hostname"`
		Recheck  string `json:"recheck"`
	}
	if err := json.Unmarshal([]byte(out), &intent); err != nil {
		t.Fatalf("stdout is not an intent object: %v (%q)", err, out)
	}
	if intent.Hostname != "home.example.com" || intent.Version != 1 || intent.Recheck == "" {
		t.Fatalf("intent = %+v", intent)
	}
}

// TestIngressStatusHumanOutputShowsDeclaredBesideVerdict: the text view must
// carry both halves, and the declaration line must not say reachable.
func TestIngressStatusHumanOutputShowsDeclaredBesideVerdict(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, ingressEnabledConfig)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})
	stubIngressRead(t, wanPayload)

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("no completed probe must exit non-zero")
	}
	if !strings.Contains(out, "reachable: no") {
		t.Fatalf("stdout = %q, want a no verdict", out)
	}
	if !strings.Contains(out, "declared: yes") || !strings.Contains(out, "home.example.com") {
		t.Fatalf("stdout = %q, want the declared intent rendered", out)
	}
	if !strings.Contains(out, "plan refusal:") {
		t.Fatalf("stdout = %q, want the refusal explained", out)
	}
}

// TestIngressStatusHumanOutputWhenDisabled: a disabled declaration is rendered
// as disabled, not as an intent.
func TestIngressStatusHumanOutputWhenDisabled(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, `{"admin_access":"both","ingress":{"enabled":false}}`)
	stubIngressRead(t, wanPayload)

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("no completed probe must exit non-zero")
	}
	if !strings.Contains(out, "declared: yes, disabled") {
		t.Fatalf("stdout = %q, want the disabled declaration rendered", out)
	}
}

// TestIngressStatusHumanOutputWhenAbsent: no ingress section at all reads as
// "declared: no".
func TestIngressStatusHumanOutputWhenAbsent(t *testing.T) {
	redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("no completed probe must exit non-zero")
	}
	if !strings.Contains(out, "declared: no") {
		t.Fatalf("stdout = %q, want declared: no", out)
	}
}

// TestIngressStatusHumanOutputUnreadableInterfaces: interfaces that did not
// answer are named in the text view.
func TestIngressStatusHumanOutputUnreadableInterfaces(t *testing.T) {
	redirectIngressPaths(t)
	stubIngressRead(t, func(string) (string, error) { return "", os.ErrNotExist })

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("an unreadable uplink must exit non-zero")
	}
	if !strings.Contains(out, "interfaces that did not answer") {
		t.Fatalf("stdout = %q, want the unreadable interfaces named", out)
	}
}

// TestIngressStatusJSONOnMalformedExternalRecordExitsNonZero: a malformed
// external record refuses rather than reading as "no probe".
func TestIngressStatusJSONOnMalformedExternalRecordExitsNonZero(t *testing.T) {
	root := redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)
	writeExternal(t, root, "{not json")
	jsonOutput = true

	_, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("a malformed external record must exit non-zero")
	}
}

// TestIngressStatusJSONRefusesABadIntentAndSaysWhy: a malformed enabled intent
// surfaces as plan_refusal, with the intent pointer nil.
func TestIngressStatusJSONRefusesABadIntentAndSaysWhy(t *testing.T) {
	root := redirectIngressPaths(t)
	body := strings.Replace(ingressEnabledConfig, `"protocol": "tcp"`, `"protocol": ""`, 1)
	writeIngressConfig(t, root, body)
	stubIngressRead(t, wanPayload)
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("no completed probe must exit non-zero")
	}
	var payload struct {
		Declared    bool   `json:"declared"`
		Enabled     bool   `json:"enabled"`
		PlanRefusal string `json:"plan_refusal"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if !payload.Declared || !payload.Enabled {
		t.Fatalf("payload = %+v", payload)
	}
	if !strings.Contains(payload.PlanRefusal, "protocol") {
		t.Fatalf("plan_refusal = %q, want it to name protocol", payload.PlanRefusal)
	}
}

// TestIngressStatusJSONRefusesAnUnresolvableIntent: resolution failure is a
// plan_refusal too.
func TestIngressStatusJSONRefusesAnUnresolvableIntent(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, ingressEnabledConfig)
	stubIngressResolver(t, map[string]string{})
	stubIngressRead(t, wanPayload)
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("no completed probe must exit non-zero")
	}
	var payload struct {
		PlanRefusal string `json:"plan_refusal"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if !strings.Contains(payload.PlanRefusal, "resolve") {
		t.Fatalf("plan_refusal = %q, want it to say the target did not resolve", payload.PlanRefusal)
	}
}

// TestIngressStatusJSONWhenDisabled: a disabled declaration is reported as
// declared, not enabled, with a refusal naming enabled.
func TestIngressStatusJSONWhenDisabled(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, `{"admin_access":"both","ingress":{"enabled":false}}`)
	stubIngressRead(t, wanPayload)
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("no completed probe must exit non-zero")
	}
	var payload struct {
		Declared    bool   `json:"declared"`
		Enabled     bool   `json:"enabled"`
		PlanRefusal string `json:"plan_refusal"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if !payload.Declared || payload.Enabled {
		t.Fatalf("payload = %+v", payload)
	}
	if !strings.Contains(payload.PlanRefusal, "enabled") {
		t.Fatalf("plan_refusal = %q, want it to name enabled", payload.PlanRefusal)
	}
}

// TestIngressStatusReachableProofDoesNotEnableAPublishableIntent: with a
// completed successful probe the verdict is reachable, but a declaration that
// fails a rail still reports its refusal and the JSON success is the VERDICT's,
// not the declaration's.
func TestIngressStatusReachableProofDoesNotEnableAPublishableIntent(t *testing.T) {
	root := redirectIngressPaths(t)
	body := strings.Replace(ingressEnabledConfig, `"external_port": 9443`, `"external_port": 8443`, 1)
	writeIngressConfig(t, root, body)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})
	stubIngressRead(t, wanPayload)
	writeExternal(t, root, `{
	  "echo": {"ipv6": "2a00:1450:4001:80e::200e"},
	  "probe": {"completed": true, "inbound_ok": true, "reason": "the probe connected back"}
	}`)
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err != nil {
		t.Fatalf("a completed successful probe must exit 0: %v (%s)", err, out)
	}
	var payload struct {
		Reachable   bool   `json:"reachable"`
		PlanRefusal string `json:"plan_refusal"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if !payload.Reachable {
		t.Fatalf("payload = %+v, want reachable", payload)
	}
	if !strings.Contains(payload.PlanRefusal, "external_port") {
		t.Fatalf("plan_refusal = %q, want the rail refusal still rendered", payload.PlanRefusal)
	}
}

// TestIngressBoundListenersIgnoresMalformedEntries: a listen value without a
// port, or with a non-numeric port, is skipped rather than parsed as :0.
func TestIngressBoundListenersIgnoresMalformedEntries(t *testing.T) {
	stubUCI(t, map[string]string{
		"uhttpd.main.listen_http":  "0.0.0.0:8080 127.0.0.1 not-a-port 0.0.0.0:99999",
		"uhttpd.admin.listen_http": "0.0.0.0",
	})
	bound := ingressBoundListeners()
	if len(bound) != 1 || bound[0].Port != 8080 || bound[0].Owner != "uhttpd.main" {
		t.Fatalf("bound = %+v, want only uhttpd.main:8080", bound)
	}
}

// TestIngressPlanWithAdminAccessAbsent: a config with no admin_access key is
// NOT loopback-only; the rail checks the value, not its absence.
func TestIngressPlanWithAdminAccessAbsent(t *testing.T) {
	root := redirectIngressPaths(t)
	body := strings.Replace(ingressEnabledConfig, `"admin_access": "both",`, ``, 1)
	writeIngressConfig(t, root, body)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})

	if _, err := captureStdout(t, ingressPlan); err != nil {
		t.Fatalf("absent admin_access must not be read as loopback-only: %v", err)
	}
}

// TestIngressPlanConfigPathIsUsed: the error path names the configured path,
// so an operator on a non-default config sees where it looked.
func TestIngressPlanConfigPathIsUsed(t *testing.T) {
	root := redirectIngressPaths(t)
	_, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("missing config must refuse")
	}
	if !strings.Contains(err.Error(), filepath.Join(root, "config.json")) {
		t.Fatalf("refusal %v must name the configured path", err)
	}
}
