package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/upstream_detector"
)

func TestEnabledBondVerifiesHealthAfterOwnedReconcile(t *testing.T) {
	app := &recordingApplier{}
	applyBondConfig([]byte(preflightTestConfig), app.run, func(upstream_detector.InterfaceEventSink) {}, &capturingLogger{})
	if len(app.scripts) != 3 {
		t.Fatalf("got %d scripts, want preflight/reconcile/health", len(app.scripts))
	}
	if !strings.Contains(app.scripts[0], "read-only preflight") {
		t.Fatalf("first script is not preflight:\n%s", app.scripts[0])
	}
	if !strings.Contains(app.scripts[1], "mptcp-bonding-owned-endpoints") {
		t.Fatalf("second script is not owned reconciliation:\n%s", app.scripts[1])
	}
	if !strings.Contains(app.scripts[2], "post-reconcile health verification") {
		t.Fatalf("third script is not health verification:\n%s", app.scripts[2])
	}
}

func TestFailedHealthIsReportedAndDoesNotClaimSuccess(t *testing.T) {
	app := &recordingApplier{}
	run := func(name string, args ...string) error {
		script := args[len(args)-1]
		app.scripts = append(app.scripts, script)
		if strings.Contains(script, "post-reconcile health verification") {
			return errors.New("owned endpoint missing")
		}
		return nil
	}
	lines := []string{}
	logger := &capturingLogger{lines: &lines}
	applyBondConfig([]byte(preflightTestConfig), run, func(upstream_detector.InterfaceEventSink) {}, logger)
	if len(app.scripts) != 4 || !strings.Contains(app.scripts[3], "owned state rolled back") {
		t.Fatalf("health failure must roll back to direct state and stop: %#v", app.scripts)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "health verification failed") || !strings.Contains(joined, "direct failover") {
		t.Fatalf("health failure must report safe fallback: %s", joined)
	}
	if strings.Contains(joined, "preflight passed") {
		t.Fatalf("health failure must not report activation success: %s", joined)
	}
}

func TestHealthFailureCanRetryOnLaterUplinkEvent(t *testing.T) {
	app := &recordingApplier{}
	healthCalls := 0
	run := func(name string, args ...string) error {
		script := args[len(args)-1]
		app.scripts = append(app.scripts, script)
		if strings.Contains(script, "post-reconcile health verification") {
			healthCalls++
			if healthCalls == 1 {
				return errors.New("endpoint not visible yet")
			}
		}
		return nil
	}
	var sink upstream_detector.InterfaceEventSink
	applyBondConfig([]byte(preflightTestConfig), run, func(s upstream_detector.InterfaceEventSink) { sink = s }, &capturingLogger{})
	if sink == nil {
		t.Fatal("health failure must retain recovery event sink")
	}
	if err := sink.HandleInterfaceDown("wan-a"); err != nil {
		t.Fatalf("later event did not retry health-gated reconciliation: %v", err)
	}
	if healthCalls != 2 {
		t.Fatalf("got %d health checks, want failed initial check plus retry", healthCalls)
	}
}
