//go:build linux

// Real-daemon integration test for the control-socket client.
//
// The unit tests in control_socket_test.go all run against fakeDaemon: a
// hand-written in-process server whose replies were transcribed from the
// daemon's parser. That proves our reader agrees with our own reading of the
// contract. It cannot prove the contract, because the same misunderstanding
// would appear on both sides.
//
// This file closes that gap. It starts the real fips-exitd binary and speaks to
// it over a real Unix socket, so every assertion below is against the daemon
// itself rather than against our model of it.
//
// TWO HOST-LEVEL CONSTRAINTS shape this file, both established by starting the
// real binary rather than by reading its docs:
//
//  1. fips-exitd needs root: it opens a raw socket and a TUN. Without root it
//     prints "raw socket: Operation not permitted" and exits.
//  2. Only ONE fips-exitd can run per host. It binds UDP/TCP 53 for client DNS
//     and creates the TUN, both of which are machine-wide. A second instance
//     fails with "create TUN device: Device or resource busy" or
//     "cannot listen on ...:53: Address already in use".
//
// So the tests here cannot run in parallel and cannot share one daemon per test
// without care: each one starts the instance it needs, and the suite must be run
// with -p 1 (or at least without t.Parallel). A daemon left behind by a crashed
// run blocks every later run; the failure message says so and names the command
// that clears it.
//
// The daemon writes its control socket mode 0600 owned by root, so the test
// reaches it through `sudo` rather than by relaxing the mode. That is not a
// workaround: the daemon owns its socket, and a gate running as the daemon's user
// sees it directly. The test harness is the unprivileged party here, not the gate.
package fips_exit

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// realDaemonEnv names the environment variable that points at a runnable
// fips-exitd. It exists so CI can supply a build without the test knowing where
// releases are unpacked.
const realDaemonEnv = "FIPS_EXITD_BIN"

// testMember is the address the daemon reports as its own in this environment.
// It is only ever used as a member of a test account; any well-formed fd00::/8
// address works, so a different host does not need a different constant.
const testMember = "fd36:3c0f:d6f:8029:ea50:958b:672e:bb0"

// findRealDaemon returns a runnable fips-exitd, or "" with a reason worth putting
// in a skip message.
func findRealDaemon() (path, why string) {
	if p := os.Getenv(realDaemonEnv); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, ""
		}
		return "", realDaemonEnv + " is set to " + p + " but that is not a file"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "no home directory to search for " + realDaemonEnv
	}
	// Release tarballs unpack to fips-exit-<version>-<triple>/fips-exitd.
	matches, _ := filepath.Glob(filepath.Join(home, "repos", "fips-exit-bin", "*", "fips-exitd"))
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && !st.IsDir() {
			return m, ""
		}
	}
	return "", "no fips-exitd found: set " + realDaemonEnv + " or unpack a release under ~/repos/fips-exit-bin"
}

// isRoot reports whether the effective user is root, which fips-exitd needs.
func isRoot() bool { return os.Geteuid() == 0 }

// sudoNonInteractive succeeds when this user can run sudo without a password,
// which is how the tests re-execute privileged commands.
func sudoNonInteractive() bool {
	return exec.Command("sudo", "-n", "true").Run() == nil
}

// sudoArgs prefixes a command with sudo when the test is not already root.
func sudoArgs(args ...string) []string {
	if isRoot() {
		return args
	}
	return append([]string{"-n"}, args...)
}

// TestRealDaemonReportsItsSkip makes the absence of the real-daemon coverage
// visible. A t.Skip in a test is easy to miss in a log; this one names the gap and
// why it is there, and it is the only test here that passes without a daemon.
func TestRealDaemonReportsItsSkip(t *testing.T) {
	if p, why := findRealDaemon(); p == "" {
		t.Logf("real-daemon integration coverage is NOT RUNNING: %s", why)
		t.Logf("the control-socket client is therefore verified only against fakeDaemon")
		return
	} else {
		t.Logf("real-daemon integration coverage is available: %s", p)
	}
	if !isRoot() && !sudoNonInteractive() {
		t.Logf("real-daemon tests will skip: fips-exitd needs root and sudo is not available without a password")
		return
	}
	t.Logf("note: only one fips-exitd can run per host (DNS :53 and the TUN are machine-wide), so these tests run serially")
}

// requireRealDaemon skips the calling test unless a daemon can be started here.
func requireRealDaemon(t *testing.T) string {
	t.Helper()
	bin, why := findRealDaemon()
	if bin == "" {
		t.Skipf("no real fips-exitd: %s", why)
	}
	if !isRoot() && !sudoNonInteractive() {
		t.Skip("fips-exitd needs root (raw socket + TUN) and sudo is not available without a password")
	}
	return bin
}

// syncBuffer is a concurrency-safe sink for a child process's combined output.
//
// os/exec starts one goroutine per non-*os.File Stdout/Stderr to copy the pipes.
// Assigning the same buffer to both means two goroutines write it while the test
// goroutine reads it — strings.Builder is not safe for that and -race catches it.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// clearStaleDaemon removes a daemon left behind by an earlier crashed run.
//
// It matches on the control-socket flag rather than the bare binary name: an
// unscoped `pkill -f fips-exitd` would kill another worktree's or another lane's
// daemon mid-run, and the victim sees that as a broken pipe rather than a failure
// it caused.
func clearStaleDaemon(t *testing.T) {
	t.Helper()
	if err := exec.Command("sudo", "-n", "pkill", "-f", "fips-exitd --control").Run(); err != nil && err.Error() != "exit status 1" {
		// exit status 1 means nothing matched, which is the good case.
		t.Logf("could not clear a stale fips-exitd (continuing): %v", err)
	}
	time.Sleep(300 * time.Millisecond)
}

// startRealDaemon starts fips-exitd with a control socket in a temp dir and waits
// for the socket to appear.
//
// --clients /dev/null is deliberate: this tests the control socket, not the
// dataplane, and an empty client list keeps the daemon off real traffic. The mesh
// interface fips0 must already exist.
func startRealDaemon(t *testing.T, bin string) (sock string, stop func()) {
	t.Helper()
	clearStaleDaemon(t)

	dir := t.TempDir()
	sock = filepath.Join(dir, "ctl.sock")

	args := sudoArgs(bin, "--control", sock, "--clients", "/dev/null")
	cmd := exec.Command("sudo", args...)
	if isRoot() {
		cmd = exec.Command(bin, "--control", sock, "--clients", "/dev/null")
	}
	// os/exec copies Stdout and Stderr on separate goroutines, and startRealDaemon
	// reads the buffer on the test goroutine. A bare strings.Builder is unsafe here:
	// two copiers write it concurrently and the test reads it, so -race reports a
	// real data race in this harness (not in the daemon).
	var out syncBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fips-exitd: %v\n%s", err, out.String())
	}
	stopped := false
	stopFn := func() {
		if stopped {
			return
		}
		stopped = true
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		// The process was started through sudo, so the child may outlive the
		// kill; clear by name so the next test is not blocked by a busy TUN.
		_ = exec.Command("sudo", "-n", "pkill", "-f", "fips-exitd --control "+sock).Run()
		time.Sleep(200 * time.Millisecond)
	}
	t.Cleanup(stopFn)

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			return sock, stopFn
		}
		time.Sleep(100 * time.Millisecond)
	}
	stopFn()
	t.Fatalf("fips-exitd did not create %s within 20s; its output was:\n%s\n"+
		"(a leftover daemon holds :53 and the TUN -- clear it with: sudo pkill -f 'fips-exitd --control')", sock, out.String())
	return "", nil
}

// pyBytes renders s as a Python bytes literal, so the helper script can send it
// with sendall without a str/bytes TypeError. strconv.Quote handles the escaping
// for a str; this keeps the b"" prefix that makes it bytes on the Python side.
func pyBytes(s string) string {
	return "b" + strconv.Quote(s)
}

// sudoDial lets the Go client open a socket the daemon created as root with mode
// 0600. ControlSocket already has a Dial seam for the fake daemon; this reuses it
// rather than changing the mode the daemon chose on purpose.
//
// The helper connects, then relays between ITS OWN stdin/stdout and the socket for
// as long as the parent keeps the pipes open. It must do the relaying itself: a
// plain dup2 of the socket onto fd 0/1 leaves the child sleeping with the socket
// idle, and the daemon closes the connection when it has answered one command.
// Relaying keeps the connection alive for the whole exchange the client expects.
//
// A gate running as the daemon's own user opens the socket directly; this bridge
// exists only because the test process is an unprivileged third party.
func sudoDial(path string) (net.Conn, error) {
	cmd := exec.Command("sudo", "-n", "python3", "-c", `
import socket, sys, select, os
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.connect(sys.argv[1])
s.setblocking(False)
while True:
    r, _, _ = select.select([s, sys.stdin.buffer], [], [], 30)
    if not r:
        break
    for ready in r:
        if ready is s:
            data = s.recv(4096)
            if not data:
                sys.stdout.buffer.flush(); sys.exit(0)
            sys.stdout.buffer.write(data); sys.stdout.buffer.flush()
        else:
            data = os.read(0, 4096)
            if not data:
                sys.stdout.buffer.flush(); sys.exit(0)
            s.sendall(data)
`, path)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// Give the child a moment to connect before the first write; without this the
	// first command races the connect and the write is lost.
	time.Sleep(300 * time.Millisecond)
	return &sudoConn{stdin: stdin, stdout: stdout, cmd: cmd}, nil
}

// sudoConn adapts the helper process's pipes to net.Conn. Deadlines are no-ops:
// the helper owns the real timeout, and every command the client sends is a
// single line the daemon answers from memory.
type sudoConn struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser
	cmd    *exec.Cmd
}

func (c *sudoConn) Read(p []byte) (int, error)  { return c.stdout.Read(p) }
func (c *sudoConn) Write(p []byte) (int, error) { return c.stdin.Write(p) }
func (c *sudoConn) Close() error {
	_ = c.stdin.Close()
	_ = c.stdout.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		_, _ = c.cmd.Process.Wait()
	}
	return nil
}
func (c *sudoConn) LocalAddr() net.Addr              { return sudoAddr{} }
func (c *sudoConn) RemoteAddr() net.Addr             { return sudoAddr{} }
func (c *sudoConn) SetDeadline(time.Time) error      { return nil }
func (c *sudoConn) SetReadDeadline(time.Time) error  { return nil }
func (c *sudoConn) SetWriteDeadline(time.Time) error { return nil }

type sudoAddr struct{}

func (sudoAddr) Network() string { return "unix" }
func (sudoAddr) String() string  { return "sudo-bridge" }

// privilegedSocketClient speaks to a socket owned by root, mode 0600, by piping
// one command at a time through `sudo python3`. It is the harness's bridge to a
// socket the gate itself would open directly as the daemon's user.
//
// Each call is a separate process because the daemon answers one command per
// connection anyway; that keeps the harness stateless and easy to read.
type privilegedSocketClient struct {
	sock    string
	timeout time.Duration
}

// exec runs one command and returns the raw reply lines. It deliberately does no
// parsing: the test asserts on the daemon's own words, and the Go client is
// exercised separately.
func (p privilegedSocketClient) exec(command string) (string, error) {
	script := fmt.Sprintf(`
import socket, sys
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.settimeout(%f)
s.connect(%q)
s.sendall(%s)
buf = b""
while True:
    chunk = s.recv(4096)
    if not chunk:
        break
    buf += chunk
    # The daemon ends every reply with a line beginning "ok" or "err". Check
    # line by line: the verdict may BE the first line (stat, grant) or follow
    # data lines (usage), so a substring test on the whole buffer misses it.
    lines = buf.decode("utf-8", "replace").split("\n")
    if any(l.startswith(("ok", "err")) for l in lines if l):
        break
sys.stdout.write(buf.decode("utf-8", "replace"))
`, p.timeout.Seconds(), p.sock, pyBytes(command+"\n"))

	cmd := exec.Command("sudo", "-n", "python3", "-c", script)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		return string(raw), fmt.Errorf("sudo python3: %v: %s", err, raw)
	}
	return string(raw), nil
}

// usageFields parses the daemon's `account <name> <granted> <in> <out> <until>`
// line into numbers, independently of the Go client. Having two readers of the
// same wire text is the point: if the client and this disagree, one is wrong.
func usageFields(t *testing.T, reply string) (name string, granted, usedIn, usedOut, until uint64) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(reply), "\n") {
		f := strings.Fields(line)
		if len(f) != 6 || f[0] != "account" {
			continue
		}
		nums := make([]uint64, 4)
		for i, raw := range f[2:] {
			v, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				t.Fatalf("daemon wrote a non-number %q in %q", raw, line)
			}
			nums[i] = v
		}
		return f[1], nums[0], nums[1], nums[2], nums[3]
	}
	t.Fatalf("no account line in reply %q", reply)
	return
}

// TestRealDaemonStatAndEpoch pins the `stat` reply against the real daemon. The
// epoch is what lets a gate notice the daemon restarted and forgot every account
// -- the difference between re-pushing a customer's grant and double-charging.
func TestRealDaemonStatAndEpoch(t *testing.T) {
	bin := requireRealDaemon(t)
	sock, _ := startRealDaemon(t, bin)
	pc := privilegedSocketClient{sock: sock, timeout: 5 * time.Second}

	reply, err := pc.exec("stat")
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !strings.Contains(reply, "epoch=") {
		t.Fatalf("stat reply has no epoch field: %q", reply)
	}
	epoch := ""
	for _, f := range strings.Fields(reply) {
		if v, ok := strings.CutPrefix(f, "epoch="); ok {
			epoch = v
		}
	}
	if epoch == "" {
		t.Fatalf("no epoch: %q", reply)
	}
	if _, err := strconv.ParseUint(epoch, 10, 64); err != nil {
		t.Fatalf("epoch %q is not a number: %v", epoch, err)
	}

	reply, err = pc.exec("usage")
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if !strings.Contains(reply, "ok 0") {
		t.Fatalf("a fresh daemon said %q, want it to report 0 accounts", reply)
	}
}

// TestRealDaemonAccountLifecycle walks the sequence a gate performs for one
// purchase -- create, read back, grant, extend, check, settle, drop -- against
// the real daemon, and cross-checks the daemon's own words against the Go client.
func TestRealDaemonAccountLifecycle(t *testing.T) {
	bin := requireRealDaemon(t)
	sock, _ := startRealDaemon(t, bin)
	pc := privilegedSocketClient{sock: sock, timeout: 5 * time.Second}
	cs := ControlSocket{Path: sock, Timeout: 5 * time.Second, Dial: sudoDial}

	if out, err := pc.exec("put lifecycle 1000000 0 0 " + testMember); err != nil {
		t.Fatalf("put: %v (%s)", err, out)
	}

	reply, err := pc.exec("usage lifecycle")
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	name, granted, in, out, until := usageFields(t, reply)
	if name != "lifecycle" || granted != 1_000_000 || in != 0 || out != 0 || until != 0 {
		t.Fatalf("after put the daemon says name=%s granted=%d in=%d out=%d until=%d", name, granted, in, out, until)
	}

	// grant is a TOTAL, not a delta: sending it twice must change nothing. This is
	// the property a poll-and-push gate rests on, because a command whose reply was
	// lost has to be safe to repeat.
	for i := 0; i < 2; i++ {
		if out, err := pc.exec("grant lifecycle 2000000"); err != nil {
			t.Fatalf("grant %d: %v (%s)", i, err, out)
		}
	}
	reply, _ = pc.exec("usage lifecycle")
	_, granted, _, _, _ = usageFields(t, reply)
	if granted != 2_000_000 {
		t.Fatalf("grant is not idempotent: granted=%d after sending 2000000 twice", granted)
	}

	// The Go client must read the same account the raw socket reports.
	acct, err := cs.Usage("lifecycle")
	if err != nil {
		t.Fatalf("ControlSocket.Usage against the real daemon: %v", err)
	}
	if acct.Granted != granted || acct.Name != "lifecycle" {
		t.Fatalf("client read %+v but the socket says granted=%d; one of the two readers is wrong", acct, granted)
	}

	// until moves an end later, and the daemon reports it back.
	end := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	if out, err := pc.exec("until lifecycle " + strconv.FormatInt(end.Unix(), 10)); err != nil {
		t.Fatalf("until: %v (%s)", err, out)
	}
	reply, _ = pc.exec("usage lifecycle")
	_, _, _, _, until = usageFields(t, reply)
	if until != uint64(end.Unix()) {
		t.Fatalf("daemon reports until=%d, sent %d -- the end does not round-trip", until, end.Unix())
	}

	// check reports how a member sits.
	if out, err := pc.exec("check " + testMember); err != nil {
		t.Fatalf("check: %v (%s)", err, out)
	}

	// Settle before drop: `usage` after `drop` is `err no-account`, so the last
	// window is lost if the order is reversed. The client enforces the order.
	final, err := cs.SettleAndDrop("lifecycle")
	if err != nil {
		t.Fatalf("SettleAndDrop against the real daemon: %v", err)
	}
	if final.Name != "lifecycle" || final.Granted != 2_000_000 {
		t.Fatalf("SettleAndDrop returned %+v, want the settled account", final)
	}
	if reply, _ := pc.exec("usage lifecycle"); !strings.Contains(reply, "err no-account") {
		t.Fatalf("after drop the daemon says %q, want err no-account", reply)
	}
}

// TestRealDaemonRestartChangesEpoch is the acceptance row that matters most: the
// daemon holds accounts in memory, so a restart loses them and changes the epoch.
// A gate that reads a missing account as "nothing bought" double-charges a paying
// customer. This proves the client can see that happen.
func TestRealDaemonRestartChangesEpoch(t *testing.T) {
	bin := requireRealDaemon(t)

	sock, stop := startRealDaemon(t, bin)
	pc := privilegedSocketClient{sock: sock, timeout: 5 * time.Second}

	if out, err := pc.exec("put before-restart 500000 0 0 " + testMember); err != nil {
		t.Fatalf("put: %v (%s)", err, out)
	}
	before, err := pc.exec("stat")
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}
	epochOf := func(reply string) string {
		for _, f := range strings.Fields(reply) {
			if v, ok := strings.CutPrefix(f, "epoch="); ok {
				return v
			}
		}
		return ""
	}
	epochBefore := epochOf(before)
	if epochBefore == "" {
		t.Fatalf("no epoch in %q", before)
	}

	// Restart on a fresh socket, which is what a service restart looks like to the
	// gate: the old socket is gone and the accounts with it.
	stop()
	sock2, _ := startRealDaemon(t, bin)
	pc2 := privilegedSocketClient{sock: sock2, timeout: 5 * time.Second}

	after, err := pc2.exec("stat")
	if err != nil {
		t.Fatalf("stat after restart: %v", err)
	}
	epochAfter := epochOf(after)
	if epochAfter == "" {
		t.Fatalf("no epoch after restart in %q", after)
	}
	if epochAfter == epochBefore {
		t.Fatalf("epoch did not change across a restart (both %s); the gate cannot detect that its accounts were lost", epochAfter)
	}

	// And the account really is gone: that is what the gate must not mistake for
	// "nothing bought".
	if reply, _ := pc2.exec("usage before-restart"); !strings.Contains(reply, "err no-account") {
		t.Fatalf("the account survived a restart (%q); the epoch check above is then not evidence of lost state", reply)
	}
}

// TestRealDaemonRefusals pins the two error shapes the client must tell apart
// from a transport failure.
func TestRealDaemonRefusals(t *testing.T) {
	bin := requireRealDaemon(t)
	sock, _ := startRealDaemon(t, bin)
	pc := privilegedSocketClient{sock: sock, timeout: 5 * time.Second}
	cs := ControlSocket{Path: sock, Timeout: 5 * time.Second, Dial: sudoDial}

	// A command the daemon does not know.
	if reply, _ := pc.exec("nonsense-command"); !strings.Contains(reply, "err command") {
		t.Fatalf("unknown command answered %q, want err command", reply)
	}
	if _, _, err := cs.Do("nonsense-command"); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("client: unknown command = %v, want a refusal", err)
	}

	// A known command with the wrong argument count.
	if reply, _ := pc.exec("put"); !strings.Contains(reply, "err arguments") {
		t.Fatalf("`put` with no arguments answered %q, want err arguments", reply)
	}
	if _, _, err := cs.Do("put"); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("client: `put` with no arguments = %v, want a refusal", err)
	}

	// A refusal from a missing account -- the shape the gate keys on when a
	// session ends.
	if reply, _ := pc.exec("usage no-such-account"); !strings.Contains(reply, "err no-account") {
		t.Fatalf("missing account answered %q, want err no-account", reply)
	}
	if _, err := cs.Usage("no-such-account"); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("client: Usage of a missing account = %v, want a refusal", err)
	}
}

// TestRealDaemonUnavailableIsDistinct keeps the other half of that distinction
// honest, and needs no daemon: a socket that is not there is ErrControlUnavailable,
// never a refusal, because a refusal would mean the command landed.
func TestRealDaemonUnavailableIsDistinct(t *testing.T) {
	cs := ControlSocket{Path: filepath.Join(t.TempDir(), "absent.sock"), Timeout: time.Second}
	if _, err := cs.Epoch(); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("Epoch on a missing socket = %v, want ErrControlUnavailable", err)
	}
}
