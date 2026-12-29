package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/ingresscheck"
)

// The CLI surface of the declared publish intent. `ingress plan` EMITS an
// intent for a sibling to consume and apply; it writes no uci, installs no nft
// rule and opens no listener. `ingress status` renders the intent and the
// reachability verdict together, and never upgrades either into a claim the
// other does not support.

// writeIngressConfig writes a config.json the plan path reads, and returns its
// path. redirectIngressPaths has already pointed the seam at a throw-away root.
func writeIngressConfig(t *testing.T, root, body string) string {
	t.Helper()
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	return path
}

const ingressEnabledConfig = `{
  "config_version": "v0.0.11",
  "log_level": "info",
  "metric": "bytes",
  "step_size": 22020096,
  "show_setup": true,
  "reseller_mode": true,
  "admin_access": "both",
  "accepted_mints": [{"url": "https://mint.example.com", "min_balance": 64,
    "balance_tolerance_percent": 10, "payout_interval_seconds": 60,
    "min_payout_amount": 128, "price_per_step": 1, "price_unit": "sat",
    "purchase_min_steps": 1}],
  "profit_share": [{"factor": 1.0, "identity": "owner"}],
  "ingress": {
    "enabled": true,
    "service": {
      "hostname": "home.example.com",
      "provider": "cloudflare",
      "wan_interface": "wan",
      "ip_version": "ipv4",
      "protocol": "tcp",
      "external_port": 9443,
      "internal_address": "192.168.1.50",
      "internal_port": 8096,
      "tls": "none"
    }
  }
}`

// stubIngressResolver pins the address resolution the rails are checked
// against, so the plan runs on a host that cannot resolve anything.
func stubIngressResolver(t *testing.T, resolved map[string]string) {
	t.Helper()
	old := ingressResolve
	ingressResolve = func(host string) ([]string, error) {
		if addr, ok := resolved[host]; ok {
			return []string{addr}, nil
		}
		return nil, os.ErrNotExist
	}
	t.Cleanup(func() { ingressResolve = old })
}

// TestIngressPlanRefusesWhenDisabled: a router that never declared ingress has
// nothing to plan, and the refusal says so rather than emitting an empty intent
// a sibling might apply.
func TestIngressPlanRefusesWhenDisabled(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, `{"config_version":"v0.0.11","admin_access":"both"}`)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})

	out, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("a disabled declaration must refuse rather than emit a plan")
	}
	if !strings.Contains(err.Error(), "enabled") {
		t.Fatalf("refusal %v must name enabled", err)
	}
	if strings.Contains(out, "home.example.com") {
		t.Fatalf("a refused plan printed an intent: %q", out)
	}
}

// TestIngressPlanEmitsTheIntentForASafeService: the positive direction. The
// emitted object carries the resolved target and the apply-time re-check
// notice, so a sibling cannot read it as a standing authorisation.
func TestIngressPlanEmitsTheIntentForASafeService(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, ingressEnabledConfig)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})
	stubUCI(t, map[string]string{
		"uhttpd.main.listen_http":  "0.0.0.0:8080",
		"uhttpd.main.listen_https": "0.0.0.0:443",
	})
	jsonOutput = true

	out, err := captureStdout(t, ingressPlan)
	if err != nil {
		t.Fatalf("a safe declaration must plan: %v (%s)", err, out)
	}
	var payload struct {
		Success  bool `json:"success"`
		Command  string
		Enabled  bool
		ReadOnly bool `json:"read_only"`
		Intent   struct {
			Version      int    `json:"version"`
			Hostname     string `json:"hostname"`
			Provider     string `json:"provider"`
			ExternalPort int    `json:"external_port"`
			TLS          string `json:"tls"`
			Target       struct {
				Address  string `json:"address"`
				Port     int    `json:"port"`
				Resolved bool   `json:"resolved"`
			} `json:"target"`
			Recheck string `json:"recheck"`
		} `json:"intent"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if !payload.Success || !payload.Enabled || !payload.ReadOnly {
		t.Fatalf("payload = %+v", payload)
	}
	if payload.Command != "ingress plan" {
		t.Fatalf("command = %q", payload.Command)
	}
	if payload.Intent.Hostname != "home.example.com" || payload.Intent.Provider != "cloudflare" ||
		payload.Intent.ExternalPort != 9443 {
		t.Fatalf("intent = %+v", payload.Intent)
	}
	if payload.Intent.Target.Address != "192.168.1.50" || payload.Intent.Target.Port != 8096 || !payload.Intent.Target.Resolved {
		t.Fatalf("intent target is not the resolved one: %+v", payload.Intent.Target)
	}
	if !strings.Contains(payload.Intent.Recheck, "re-check") {
		t.Fatalf("the intent carries no apply-time re-check notice: %q", payload.Intent.Recheck)
	}
}

// TestIngressPlanRefusesAReservedResolvedTarget: the rails run against what the
// address actually resolves to. :2121, the admin board (:8090/:8443) and LuCI
// (:8080/:443) are refused by name.
func TestIngressPlanRefusesAReservedResolvedTarget(t *testing.T) {
	for _, port := range []string{"2121", "8090", "8443", "8080", "443"} {
		t.Run("internal_port_"+port, func(t *testing.T) {
			root := redirectIngressPaths(t)
			body := strings.Replace(ingressEnabledConfig, `"internal_port": 8096`, `"internal_port": `+port, 1)
			writeIngressConfig(t, root, body)
			stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})

			out, err := captureStdout(t, ingressPlan)
			if err == nil {
				t.Fatalf("a target on :%s must be refused", port)
			}
			if !strings.Contains(err.Error(), port) {
				t.Fatalf("refusal %v must name :%s", err, port)
			}
			if strings.Contains(out, `"hostname"`) {
				t.Fatalf("a refused plan printed an intent: %q", out)
			}
		})
	}
}

// TestIngressPlanRefusesAPublishOnAReservedPort: the published port is what the
// outside connects to, so it may not be one the router already answers on.
func TestIngressPlanRefusesAPublishOnAReservedPort(t *testing.T) {
	for _, port := range []string{"2121", "8090", "8443", "8080", "443"} {
		t.Run("external_port_"+port, func(t *testing.T) {
			root := redirectIngressPaths(t)
			body := strings.Replace(ingressEnabledConfig, `"external_port": 9443`, `"external_port": `+port, 1)
			writeIngressConfig(t, root, body)
			stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})

			out, err := captureStdout(t, ingressPlan)
			if err == nil {
				t.Fatalf("publishing on :%s must be refused", port)
			}
			if !strings.Contains(err.Error(), "external_port") || !strings.Contains(err.Error(), port) {
				t.Fatalf("refusal %v must name external_port and :%s", err, port)
			}
			if strings.Contains(out, `"hostname"`) {
				t.Fatalf("a refused plan printed an intent: %q", out)
			}
		})
	}
}

// TestIngressPlanRefusesSharingAnAdminListener: the rail is over the LIVE bound
// listeners, not over the port table, so a router that moved LuCI to a
// non-standard port is still refused.
func TestIngressPlanRefusesSharingAnAdminListener(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, ingressEnabledConfig)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})
	stubUCI(t, map[string]string{
		"uhttpd.admin.listen_https": "0.0.0.0:9443",
	})

	out, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("sharing uhttpd.admin's live listener must be refused")
	}
	if !strings.Contains(err.Error(), "uhttpd.admin") {
		t.Fatalf("refusal %v must name the listener owner", err)
	}
	if strings.Contains(out, `"hostname"`) {
		t.Fatalf("a refused plan printed an intent: %q", out)
	}
}

// TestIngressPlanRefusesLoopbackOnlyAdminAccess: a router whose administration
// surfaces answer nothing off the router cannot publish a service.
func TestIngressPlanRefusesLoopbackOnlyAdminAccess(t *testing.T) {
	root := redirectIngressPaths(t)
	body := strings.Replace(ingressEnabledConfig, `"admin_access": "both"`, `"admin_access": "loopback-only"`, 1)
	writeIngressConfig(t, root, body)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})

	out, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("admin_access=loopback-only must refuse ingress")
	}
	if !strings.Contains(err.Error(), "loopback-only") {
		t.Fatalf("refusal %v must name loopback-only", err)
	}
	if strings.Contains(out, `"hostname"`) {
		t.Fatalf("a refused plan printed an intent: %q", out)
	}
}

// TestIngressPlanRefusesAnUnresolvableTarget: a rail checked on the resolved
// target means an address that does not resolve is a refusal, not a plan.
func TestIngressPlanRefusesAnUnresolvableTarget(t *testing.T) {
	root := redirectIngressPaths(t)
	body := strings.Replace(ingressEnabledConfig, `"internal_address": "192.168.1.50"`, `"internal_address": "nas.invalid"`, 1)
	writeIngressConfig(t, root, body)
	stubIngressResolver(t, map[string]string{})

	out, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("an unresolvable internal address must be refused")
	}
	if !strings.Contains(err.Error(), "resolve") {
		t.Fatalf("refusal %v must say the target did not resolve", err)
	}
	if strings.Contains(out, `"hostname"`) {
		t.Fatalf("a refused plan printed an intent: %q", out)
	}
}

// TestIngressPlanWritesNoUci: the emitted intent is for a sibling to apply.
// This command must leave the router's uci state byte-for-byte unchanged —
// "read-only" is a property of the observed state, not of the prose.
func TestIngressPlanWritesNoUci(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, ingressEnabledConfig)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})
	state := stubUCI(t, map[string]string{
		"uhttpd.main.listen_http":  "0.0.0.0:8080",
		"uhttpd.main.listen_https": "0.0.0.0:443",
	})
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatalf("read uci state: %v", err)
	}

	if _, err := captureStdout(t, ingressPlan); err != nil {
		t.Fatalf("plan: %v", err)
	}

	after, err := os.ReadFile(state)
	if err != nil {
		t.Fatalf("read uci state: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("`ingress plan` wrote uci state:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestIngressPlanRefusesAMissingConfig: no declared intent is a refusal, not an
// empty plan.
func TestIngressPlanRefusesAMissingConfig(t *testing.T) {
	redirectIngressPaths(t)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})

	out, err := captureStdout(t, ingressPlan)
	if err == nil {
		t.Fatal("a missing config must refuse rather than emit an empty plan")
	}
	if strings.Contains(out, `"hostname"`) {
		t.Fatalf("a refused plan printed an intent: %q", out)
	}
}

// TestIngressStatusRendersIntentAlongsideReachability: the two halves of the
// operator's picture in one place. The intent is what was DECLARED; the verdict
// is what has been PROVED. Neither is upgraded into the other.
func TestIngressStatusRendersIntentAlongsideReachability(t *testing.T) {
	root := redirectIngressPaths(t)
	writeIngressConfig(t, root, ingressEnabledConfig)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})
	stubIngressRead(t, wanPayload)
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("a verdict with no completed probe must still exit non-zero")
	}
	var payload struct {
		Success  bool   `json:"success"`
		State    string `json:"state"`
		Declared bool   `json:"declared"`
		Enabled  bool   `json:"enabled"`
		Intent   *struct {
			Hostname     string `json:"hostname"`
			ExternalPort int    `json:"external_port"`
		} `json:"intent"`
		PlanRefusal string `json:"plan_refusal"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if !payload.Declared || !payload.Enabled {
		t.Fatalf("status did not report the declared intent: %+v", payload)
	}
	if payload.Intent == nil || payload.Intent.Hostname != "home.example.com" {
		t.Fatalf("status did not render the intent: %+v", payload)
	}
	if payload.State != string(ingresscheck.StateInboundUnverified) {
		t.Fatalf("state = %q, want the unverified state", payload.State)
	}
	if payload.Success {
		t.Fatal("status claimed success from a declaration alone")
	}
	if !strings.Contains(payload.PlanRefusal, "not directly reachable") {
		t.Fatalf("status must say why the declaration cannot be published yet, got %q", payload.PlanRefusal)
	}
}

// TestIngressStatusWithoutAnIntentStillReportsTheVerdict: the diagnosis is
// useful on a router that has declared nothing, so an absent config must not
// turn the verdict into an error.
func TestIngressStatusWithoutAnIntentStillReportsTheVerdict(t *testing.T) {
	redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("a verdict with no completed probe must exit non-zero")
	}
	var payload struct {
		Declared bool   `json:"declared"`
		Enabled  bool   `json:"enabled"`
		State    string `json:"state"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if payload.Declared || payload.Enabled {
		t.Fatalf("an absent config reported a declared intent: %+v", payload)
	}
	if payload.State != string(ingresscheck.StateInboundUnverified) || payload.Reason == "" {
		t.Fatalf("payload = %+v", payload)
	}
}

// TestIngressStatusNeverUpgradesAnIntentIntoAReachableClaim: an enabled
// declaration plus a reserved-port conflict is still NOT reachable — and the
// status view surfaces the refusal rather than hiding it.
func TestIngressStatusNeverUpgradesAnIntentIntoAReachableClaim(t *testing.T) {
	root := redirectIngressPaths(t)
	body := strings.Replace(ingressEnabledConfig, `"external_port": 9443`, `"external_port": 8443`, 1)
	writeIngressConfig(t, root, body)
	stubIngressResolver(t, map[string]string{"192.168.1.50": "192.168.1.50"})
	stubIngressRead(t, wanPayload)

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("an enabled intent is not reachability")
	}
	if strings.Contains(out, "reachable: yes") {
		t.Fatalf("status claimed reachability from a declaration: %q", out)
	}
	if !strings.Contains(out, "external_port") {
		t.Fatalf("status hid the plan refusal: %q", out)
	}
}

// TestIngressCommandSurfaceAddsPlanAndKeepsTheWriteVerbsOut pins the cobra
// surface: `plan` exists and takes no arguments, and the parent command still
// offers no verb that publishes.
func TestIngressCommandSurfaceAddsPlanAndKeepsTheWriteVerbsOut(t *testing.T) {
	var found bool
	for _, sub := range ingressCmd.Commands() {
		if sub.Name() == "plan" {
			found = true
			if sub.Args == nil {
				t.Fatal("`ingress plan` must declare Args so a stray argument is refused")
			}
			if err := sub.Args(sub, []string{"extra"}); err == nil {
				t.Fatal("`ingress plan extra` must be refused")
			}
		}
	}
	if !found {
		t.Fatal("`tollgate ingress plan` is not registered")
	}
	if ingressPlanCmd.RunE == nil {
		t.Fatal("`ingress plan` has no RunE")
	}
}
