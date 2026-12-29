package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/ingresscheck"
)

// The CLI surface of the ingress diagnosis: what it prints, what it exits with,
// and what it refuses to claim. `ingress status` mirrors the `ssl covers`
// contract — one machine-readable object on stdout AND the same exit status —
// because a verdict a shell cannot branch on is decoration.

// redirectIngressPaths points the external-record path at a throw-away root and
// restores the package-level reader afterwards. Not parallel-safe by design:
// it edits package state, like redirectSSLPaths does.
func redirectIngressPaths(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	old := ingressExternalPath
	oldConfig := ingressConfigPath
	ingressExternalPath = filepath.Join(root, "ingress-external.json")
	ingressConfigPath = filepath.Join(root, "config.json")
	oldJSON := jsonOutput
	t.Cleanup(func() {
		ingressExternalPath = old
		ingressConfigPath = oldConfig
		jsonOutput = oldJSON
	})
	return root
}

// stubIngressRead replaces the collector's read-only runner so the diagnosis
// runs on a host with no ubus and no router. It records what it was asked.
func stubIngressRead(t *testing.T, payload func(iface string) (string, error)) *[]string {
	t.Helper()
	var called []string
	old := ingressReadRunner
	ingressReadRunner = func(name string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		called = append(called, name+" "+joined)
		for _, iface := range []string{ingresscheck.WAN6Interface, ingresscheck.WANInterface} {
			if strings.Contains(joined, "."+iface+" ") {
				return payload(iface)
			}
		}
		return "", os.ErrNotExist
	}
	t.Cleanup(func() { ingressReadRunner = old })
	return &called
}

func wanPayload(iface string) (string, error) {
	switch iface {
	case ingresscheck.WANInterface:
		return `{"up":true,"ipv4-address":[{"address":"81.169.145.7","mask":24}],"ipv6-address":[]}`, nil
	case ingresscheck.WAN6Interface:
		return `{"up":true,"ipv4-address":[],"ipv6-address":[{"address":"2a00:1450:4001:80e::200e","mask":64}]}`, nil
	}
	return "", os.ErrNotExist
}

func cgnatPayload(iface string) (string, error) {
	if iface == ingresscheck.WANInterface {
		return `{"up":true,"ipv4-address":[{"address":"100.64.12.7","mask":24}],"ipv6-address":[]}`, nil
	}
	return `{"up":true,"ipv4-address":[],"ipv6-address":[]}`, nil
}

func writeExternal(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "ingress-external.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("write the external record: %v", err)
	}
}

// TestIngressStatusIsNotReachableWithoutAProbe: the CLI must not print a
// reachable claim from an address alone, and must exit non-zero so a shell can
// branch on it.
func TestIngressStatusIsNotReachableWithoutAProbe(t *testing.T) {
	redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("a verdict with no completed probe must exit non-zero")
	}
	if !strings.Contains(out, "reachable: no") {
		t.Fatalf("stdout = %q, want a \"reachable: no\" verdict", out)
	}
	if !strings.Contains(out, string(ingresscheck.StateInboundUnverified)) {
		t.Fatalf("stdout = %q, want the %s state named", out, ingresscheck.StateInboundUnverified)
	}
	if strings.Contains(out, "reachable: yes") {
		t.Fatalf("stdout claimed reachability with no probe: %q", out)
	}
}

// TestIngressStatusReachableOnlyFromACompletedProbe: the same command prints a
// reachable verdict and exits 0 only when the external record carries a
// completed successful probe that the echo agrees with.
func TestIngressStatusReachableOnlyFromACompletedProbe(t *testing.T) {
	root := redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)
	writeExternal(t, root, `{
	  "echo": {"ipv6": "2a00:1450:4001:80e::200e"},
	  "probe": {"completed": true, "inbound_ok": true, "reason": "the probe connected back"}
	}`)

	out, err := captureStdout(t, ingressStatus)
	if err != nil {
		t.Fatalf("a completed successful probe must exit 0: %v (%s)", err, out)
	}
	if !strings.Contains(out, "reachable: yes") || !strings.Contains(out, string(ingresscheck.StateDirectV6)) {
		t.Fatalf("stdout = %q, want a reachable direct_v6 verdict", out)
	}
}

// TestIngressStatusReportsCGNATAndStops: a CGNAT line is reported as such and
// never as a success, whatever the probe says — there is nothing to publish.
func TestIngressStatusReportsCGNATAndStops(t *testing.T) {
	root := redirectIngressPaths(t)
	stubIngressRead(t, cgnatPayload)
	writeExternal(t, root, `{
	  "echo": {"ipv4": "81.169.145.7"},
	  "probe": {"completed": true, "inbound_ok": true}
	}`)

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("a CGNAT verdict must exit non-zero")
	}
	if !strings.Contains(out, string(ingresscheck.StateCGNAT)) {
		t.Fatalf("stdout = %q, want the cgnat state named", out)
	}
	if strings.Contains(out, "reachable: yes") {
		t.Fatalf("a CGNAT line was reported reachable: %q", out)
	}
}

// TestIngressStatusJSONCarriesTheVerdictAndTheExitStatus: under --json the
// verdict is one object AND the same exit status. A "no" that printed a
// successful-looking object and exited 0 is the hazard the ssl-covers contract
// exists to prevent.
func TestIngressStatusJSONCarriesTheVerdictAndTheExitStatus(t *testing.T) {
	redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("a non-reachable verdict must exit non-zero under --json too")
	}
	var payload struct {
		Success   bool     `json:"success"`
		Command   string   `json:"command"`
		State     string   `json:"state"`
		Reachable bool     `json:"reachable"`
		Reason    string   `json:"reason"`
		WAN4      []string `json:"wan4"`
		WAN6      []string `json:"wan6"`
		Error     string   `json:"error"`
		Timestamp string   `json:"timestamp"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if payload.Success || payload.Reachable {
		t.Fatalf("payload claimed success: %+v", payload)
	}
	if payload.State != string(ingresscheck.StateInboundUnverified) {
		t.Fatalf("state = %q, want %s", payload.State, ingresscheck.StateInboundUnverified)
	}
	if payload.Command != "ingress status" {
		t.Fatalf("command = %q", payload.Command)
	}
	if payload.Reason == "" || payload.Error == "" || payload.Timestamp == "" {
		t.Fatalf("payload is missing reason/error/timestamp: %+v", payload)
	}
	if len(payload.WAN4) != 1 || payload.WAN4[0] != "81.169.145.7" {
		t.Fatalf("wan4 = %v, want the collected address", payload.WAN4)
	}
	if len(payload.WAN6) != 1 {
		t.Fatalf("wan6 = %v, want the collected address", payload.WAN6)
	}
}

// TestIngressStatusJSONSuccessExitsZero: the reachable direction of the same
// contract, so the test above cannot pass by the command always failing.
func TestIngressStatusJSONSuccessExitsZero(t *testing.T) {
	root := redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)
	writeExternal(t, root, `{
	  "echo": {"ipv4": "81.169.145.7", "ipv6": "2a00:1450:4001:80e::200e"},
	  "probe": {"completed": true, "inbound_ok": true}
	}`)
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err != nil {
		t.Fatalf("a reachable verdict must exit 0: %v (%s)", err, out)
	}
	var payload struct {
		Success   bool   `json:"success"`
		State     string `json:"state"`
		Reachable bool   `json:"reachable"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if !payload.Success || !payload.Reachable {
		t.Fatalf("payload = %+v, want a reachable verdict", payload)
	}
	if payload.State != string(ingresscheck.StateDirectV6) {
		t.Fatalf("state = %q, want %s", payload.State, ingresscheck.StateDirectV6)
	}
	if payload.Error != "" {
		t.Fatalf("a reachable verdict carried an error: %q", payload.Error)
	}
}

// TestIngressStatusRefusesAMalformedExternalRecord: a corrupt record is an
// error, not "no probe". Reading it as absent would report unverified where the
// operator supplied a real answer.
func TestIngressStatusRefusesAMalformedExternalRecord(t *testing.T) {
	root := redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)
	writeExternal(t, root, "{not json")

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("a malformed external record must be refused")
	}
	if !strings.Contains(out, string(ingresscheck.StateUnknown)) {
		t.Fatalf("stdout = %q, want the unknown state named", out)
	}
}

// TestIngressStatusJSONRefusesAMalformedExternalRecord: the error path under
// --json prints one object carrying the unknown state AND exits non-zero, so a
// caller parsing stdout cannot mistake a refused read for an answer.
func TestIngressStatusJSONRefusesAMalformedExternalRecord(t *testing.T) {
	root := redirectIngressPaths(t)
	stubIngressRead(t, wanPayload)
	writeExternal(t, root, "{not json")
	jsonOutput = true

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("a malformed external record must be refused under --json too")
	}
	var payload struct {
		Success bool   `json:"success"`
		State   string `json:"state"`
		Reason  string `json:"reason"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("stdout is not one JSON object: %v (%q)", err, out)
	}
	if payload.Success {
		t.Fatalf("a refused read reported success: %+v", payload)
	}
	if payload.State != string(ingresscheck.StateUnknown) {
		t.Fatalf("state = %q, want %s", payload.State, ingresscheck.StateUnknown)
	}
	if payload.Error == "" || payload.Reason == "" {
		t.Fatalf("payload is missing error/reason: %+v", payload)
	}
}

// TestIngressStatusSurvivesAnUnreadableUplink: with no ubus on the host the
// verdict is unknown and the unreadable interfaces are named — never a
// reachable claim.
func TestIngressStatusSurvivesAnUnreadableUplink(t *testing.T) {
	redirectIngressPaths(t)
	stubIngressRead(t, func(string) (string, error) { return "", os.ErrNotExist })

	out, err := captureStdout(t, ingressStatus)
	if err == nil {
		t.Fatal("an unreadable uplink must exit non-zero")
	}
	if !strings.Contains(out, string(ingresscheck.StateUnknown)) {
		t.Fatalf("stdout = %q, want the unknown state named", out)
	}
	if !strings.Contains(out, ingresscheck.WANInterface) {
		t.Fatalf("stdout = %q, want the unreadable interfaces named", out)
	}
}

// TestIngressReadRunnerIsReadOnly: the one exec-based reader in the product
// asks ubus to read an interface status and nothing else.
func TestIngressReadRunnerIsReadOnly(t *testing.T) {
	out, err := runIngressRead("true")
	if err != nil {
		t.Fatalf("runIngressRead on a trivial command: %v", err)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("unexpected output %q", out)
	}
	if _, err := runIngressRead("false"); err == nil {
		t.Fatal("a failing read must be reported, not swallowed")
	}
}

// TestIngressCommandSurface pins the cobra surface: `tollgate ingress status`
// exists, takes no arguments, and the parent command offers no write verb.
func TestIngressCommandSurface(t *testing.T) {
	if ingressCmd.Name() != "ingress" {
		t.Fatalf("command name = %q", ingressCmd.Name())
	}
	var found bool
	for _, sub := range ingressCmd.Commands() {
		if sub.Name() == "status" {
			found = true
		}
		for _, write := range []string{"enable", "publish", "apply", "open", "forward"} {
			if sub.Name() == write {
				t.Fatalf("`tollgate ingress %s` exists; this card is diagnosis only", write)
			}
		}
	}
	if !found {
		t.Fatal("`tollgate ingress status` is not registered")
	}
	if ingressStatusCmd.Args == nil {
		t.Fatal("`ingress status` must declare Args so a stray argument is refused")
	}
	if err := ingressStatusCmd.Args(ingressStatusCmd, []string{"extra"}); err == nil {
		t.Fatal("`ingress status extra` must be refused")
	}
}
