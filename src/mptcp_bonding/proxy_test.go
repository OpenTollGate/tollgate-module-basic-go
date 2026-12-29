package mptcp_bonding

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func proxyTestConfig() *Config {
	c := validConfig()
	c.Transport = TransportProxyTerminated
	return c
}

func TestProxyScriptsGatedAndSecretNotRendered(t *testing.T) {
	plain := validConfig()
	if plain.ProxyEnabled() || plain.ProxyApplyScript() != "" || plain.ProxyStatusJSON() != `{"enabled":false}` {
		t.Fatal("default advertised-address config must not enable local proxy")
	}
	c := proxyTestConfig()
	a := c.ProxyApplyScript()
	for _, want := range []string{
		"mptcp-bonding-owned-proxy.pid",
		"TOLLGATE_MPTCP_PROXY_PASSWORD",
		"chmod 0600",
		"mptcp_bonding: owned local proxy started",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("proxy apply script missing %q:\n%s", want, a)
		}
	}
	if strings.Contains(a, c.Password) || strings.Contains(c.ProxyStatusJSON(), c.Password) {
		t.Fatal("proxy script/status leaked password material")
	}
	if strings.Contains(a, "killall") || strings.Contains(a, "pkill") || strings.Contains(a, "kill -9") {
		t.Fatalf("proxy script must not wildcard-kill processes:\n%s", a)
	}
	f := c.ProxyFlushScript()
	if !strings.Contains(f, "old_start") || !strings.Contains(f, "rm -f") {
		t.Fatalf("proxy flush must verify pid identity and remove owned files:\n%s", f)
	}
	rollback := c.RollbackToDirectScript()
	if !strings.Contains(rollback, "mptcp-bonding-owned-proxy.pid") {
		t.Fatalf("rollback must stop owned proxy:\n%s", rollback)
	}
	health := c.PostReconcileHealthScript()
	if !strings.Contains(health, "owned proxy is not live") || !strings.Contains(health, "owned proxy identity drifted") {
		t.Fatalf("health must verify owned proxy:\n%s", health)
	}
}

func waitFor(t *testing.T, cond func() bool, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met before deadline")
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// Zombies are not live.
	fields := strings.Fields(string(data))
	return len(fields) > 2 && fields[2] != "Z"
}

func TestProxyApplyReconcileAndFlushWithMockedBinary(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	logPath := filepath.Join(dir, "proxy.log")
	bin := filepath.Join(dir, "mock-proxy")
	mock := "#!/bin/sh\n" +
		"cfg=\nprev=\nfor a in \"$@\"; do if [ \"$prev\" = \"-c\" ]; then cfg=\"$a\"; fi; prev=\"$a\"; done\n" +
		"echo \"PID=$$ ARGS=$*\" >> \"$PROXY_LOG\"\n" +
		"if [ -n \"$cfg\" ]; then echo \"CFG=$(cat \"$cfg\")\" >> \"$PROXY_LOG\"; fi\n" +
		"trap 'exit 0' TERM INT\n" +
		"while :; do sleep 1; done\n"
	if err := os.WriteFile(bin, []byte(mock), 0755); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"TOLLGATE_MPTCP_PROXY_BIN="+bin,
		"TOLLGATE_MPTCP_STATE_DIR="+stateDir,
		"PROXY_LOG="+logPath,
		"TOLLGATE_MPTCP_PROXY_PASSWORD=fixture-dynamic-value", // pragma: allowlist secret
	)
	run := func(script string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script failed: %v\n%s\nscript:\n%s", err, out, script)
		}
	}
	readPid := func() int {
		raw, err := os.ReadFile(filepath.Join(stateDir, "mptcp-bonding-owned-proxy.pid"))
		if err != nil {
			t.Fatal(err)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid
	}
	cfg := proxyTestConfig()
	run(cfg.ProxyApplyScript())
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(stateDir, "mptcp-bonding-owned-proxy.pid"))
		return err == nil
	}, 2*time.Second)
	pid1 := readPid()
	if !processAlive(pid1) {
		t.Fatalf("mock proxy pid %d not alive", pid1)
	}
	waitFor(t, func() bool {
		raw, _ := os.ReadFile(logPath)
		return strings.Count(string(raw), "PID=") == 1 && strings.Contains(string(raw), "CFG=")
	}, 2*time.Second)
	rawLog, _ := os.ReadFile(logPath)
	if !strings.Contains(string(rawLog), `"password":"fixture-dynamic-value"`) {
		t.Fatalf("mock proxy did not read owned config: %s", rawLog)
	}
	info, err := os.Stat(filepath.Join(stateDir, "mptcp-bonding-owned-proxy.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("owned proxy config must be 0600: info=%v err=%v", info, err)
	}
	// Same identity is a no-op.
	run(cfg.ProxyApplyScript())
	if got := readPid(); got != pid1 {
		t.Fatalf("no-op changed pid: got %d want %d", got, pid1)
	}
	rawLog, _ = os.ReadFile(logPath)
	if strings.Count(string(rawLog), "PID=") != 1 {
		t.Fatalf("no-op restarted proxy: %s", rawLog)
	}
	// Changed identity restarts owned proxy.
	changed := proxyTestConfig()
	changed.SocksPort = 1083
	run(changed.ProxyApplyScript())
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(stateDir, "mptcp-bonding-owned-proxy.pid"))
		return err == nil
	}, 2*time.Second)
	pid2 := readPid()
	waitFor(t, func() bool { return pid2 != pid1 && processAlive(pid2) }, 2*time.Second)
	waitFor(t, func() bool { return !processAlive(pid1) }, 3*time.Second)
	// Flush stops only the owned pid and removes files.
	run(changed.ProxyFlushScript())
	waitFor(t, func() bool { return !processAlive(pid2) }, 3*time.Second)
	for _, name := range []string{"mptcp-bonding-owned-proxy.pid", "mptcp-bonding-owned-proxy.start", "mptcp-bonding-owned-proxy.fp", "mptcp-bonding-owned-proxy.json"} {
		if _, err := os.Stat(filepath.Join(stateDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s not removed after flush", name)
		}
	}
	_ = syscall.Kill(pid2, syscall.SIGKILL)
}
