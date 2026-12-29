package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/upstream_detector"
)

const preflightTestConfig = `{"enabled":true,"server":"192.0.2.20:443","method":"chacha20-ietf-poly1305","password":"fixture-not-a-real-credential","policy":"guest_only","steering_cidr":"198.51.100.0/24","socks_port":1081,"tproxy_port":1082,"fwmark":"0x1","fwmark_table":100,"uplinks":[{"interface":"wan-a","address":"192.0.2.10"},{"interface":"wan-b","address":"198.51.100.10"}]}`

func TestEnabledBondRunsPreflightBeforeReconcile(t *testing.T) {
	app := &recordingApplier{}
	registered := false
	applyBondConfig([]byte(preflightTestConfig), app.run, func(upstream_detector.InterfaceEventSink) { registered = true }, &capturingLogger{})
	if !registered {
		t.Fatal("successful preflight must permit reconciler registration")
	}
	if len(app.scripts) != 3 {
		t.Fatalf("got %d scripts, want preflight then reconcile then health", len(app.scripts))
	}
	if !strings.Contains(app.scripts[0], "read-only preflight") {
		t.Fatalf("first script is not preflight:\n%s", app.scripts[0])
	}
	if !strings.Contains(app.scripts[1], "mptcp-bonding-owned-endpoints") {
		t.Fatalf("second script is not owned endpoint reconciliation:\n%s", app.scripts[1])
	}
	if !strings.Contains(app.scripts[2], "post-reconcile health verification") {
		t.Fatalf("third script is not health verification:\n%s", app.scripts[2])
	}
}

func TestFailedPreflightBlocksMutationButRetainsRecoverySink(t *testing.T) {
	app := &recordingApplier{}
	preflightErr := errors.New("kernel MPTCP unavailable")
	run := func(name string, args ...string) error {
		script := args[len(args)-1]
		app.scripts = append(app.scripts, script)
		if strings.Contains(script, "read-only preflight") {
			return preflightErr
		}
		return nil
	}
	registered := false
	logLines := []string{}
	logger := &capturingLogger{lines: &logLines}
	applyBondConfig([]byte(preflightTestConfig), run, func(upstream_detector.InterfaceEventSink) { registered = true }, logger)
	if !registered {
		t.Fatal("failed preflight must retain the event sink for later recovery")
	}
	if len(app.scripts) != 1 || !strings.Contains(app.scripts[0], "read-only preflight") {
		t.Fatalf("failed preflight attempted another runtime action: %#v", app.scripts)
	}
	joined := strings.Join(logLines, "\n")
	if !strings.Contains(joined, "preflight failed") || !strings.Contains(joined, "direct failover") {
		t.Fatalf("failure must report safe fallback: %s", joined)
	}
	if strings.Contains(strings.Join(app.scripts, "\n"), "endpoint add") {
		t.Fatal("failed preflight must not attempt endpoint mutation")
	}
}

func TestLaterUplinkEventRetriesPreflightAndRecovers(t *testing.T) {
	app := &recordingApplier{}
	preflightCalls := 0
	run := func(name string, args ...string) error {
		script := args[len(args)-1]
		app.scripts = append(app.scripts, script)
		if strings.Contains(script, "read-only preflight") {
			preflightCalls++
			if preflightCalls == 1 {
				return errors.New("uplink not ready")
			}
		}
		return nil
	}
	var sink upstream_detector.InterfaceEventSink
	raw := strings.Replace(preflightTestConfig, `,"address":"192.0.2.10"`, "", 1)
	applyBondConfig([]byte(raw), run, func(s upstream_detector.InterfaceEventSink) { sink = s }, &capturingLogger{})
	if sink == nil {
		t.Fatal("recovery event sink was not registered")
	}
	if err := sink.HandleInterfaceUp("wan-a", "192.0.2.10"); err != nil {
		t.Fatalf("recovery event failed: %v", err)
	}
	if preflightCalls != 2 {
		t.Fatalf("got %d preflight calls, want initial failure plus retry", preflightCalls)
	}
	if len(app.scripts) != 4 || !strings.Contains(app.scripts[2], "mptcp-bonding-owned-endpoints") || !strings.Contains(app.scripts[3], "post-reconcile health verification") {
		t.Fatalf("recovery did not gate, apply, and verify owned state: %#v", app.scripts)
	}
}

func TestDisabledBondDoesNotRunActivationPreflight(t *testing.T) {
	app := &recordingApplier{}
	applyBondConfig([]byte(`{"enabled":false}`), app.run, func(upstream_detector.InterfaceEventSink) {}, &capturingLogger{})
	if len(app.scripts) != 1 || strings.Contains(app.scripts[0], "read-only preflight") {
		t.Fatalf("disabled bond must only perform owned teardown: %#v", app.scripts)
	}
}
