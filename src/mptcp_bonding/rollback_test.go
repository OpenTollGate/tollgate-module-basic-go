package mptcp_bonding

import (
	"strings"
	"testing"
	"time"
)

func TestRollbackTimerIsBoundedAndCancellable(t *testing.T) {
	now := time.Unix(100, 0)
	for _, window := range []time.Duration{0, MinRollbackWindow / 2, MaxRollbackWindow + time.Second} {
		if _, err := NewRollbackTimer(now, window); err == nil {
			t.Fatalf("window %s accepted", window)
		}
	}
	timer, err := NewRollbackTimer(now, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !timer.Armed() || timer.Expired(now) || !timer.Expired(now.Add(30*time.Second)) {
		t.Fatalf("timer deadline behavior wrong: armed=%v", timer.Armed())
	}
	timer.Cancel()
	if timer.Armed() || timer.Expired(now.Add(time.Hour)) {
		t.Fatal("cancelled timer must not expire")
	}
	var nilTimer *RollbackTimer
	if nilTimer.Armed() || nilTimer.Expired(now.Add(time.Hour)) {
		t.Fatal("nil timer must be inert")
	}
	nilTimer.Cancel()
}

func TestRollbackToDirectScriptRemovesOnlyOwnedState(t *testing.T) {
	c := validConfig()
	s := c.RollbackToDirectScript()
	for _, want := range []string{
		"mptcp-bonding-owned-endpoints",
		"mptcp-bonding-owned-routing",
		"mptcp_bonding: owned state rolled back; direct failover retained",
		"ip mptcp endpoint delete id",
		"ip route del default via",
		"ip rule del fwmark",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rollback script missing %q:\n%s", want, s)
		}
	}
	for _, forbidden := range []string{
		"endpoint flush", "route flush", "rule flush", "route replace",
		"endpoint add", "route add", "rule add", c.Password,
	} {
		if strings.Contains(s, forbidden) {
			t.Errorf("rollback script contains forbidden %q:\n%s", forbidden, s)
		}
	}
	if got := (&Config{}).RollbackToDirectScript(); got != "" {
		t.Fatalf("disabled rollback must be no-op: %q", got)
	}
	var nilCfg *Config
	if got := nilCfg.RollbackToDirectScript(); got != "" {
		t.Fatalf("nil rollback must be no-op: %q", got)
	}
}
