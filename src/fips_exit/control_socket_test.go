package fips_exit

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A fake fips-exitd. It speaks the daemon's wire format exactly as the parser in
// src/main.rs does: one command a line, data lines first, then a verdict line
// beginning with "ok <n>" or "err <reason>". It is deliberately a state machine
// rather than a canned-response stub, because the defects worth catching here are
// about what a SEQUENCE of commands does — `put` replacing members, `until` only
// ever moving later, `drop` removing the account that `usage` needs.
type fakeDaemon struct {
	accounts map[string]*fakeAccount
	epoch    uint64
	// commands records every line received, so a test can assert on the order.
	commands []string
	// refuse makes the next command with this prefix fail.
	refuse string
}

type fakeAccount struct {
	granted, in, out uint64
	members          []string
	until            int64
}

func newFakeDaemon() *fakeDaemon {
	return &fakeDaemon{accounts: map[string]*fakeAccount{}, epoch: 7}
}

func (f *fakeDaemon) serve(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "control.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
		_ = os.Remove(path)
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				buf := make([]byte, 4096)
				n, _ := c.Read(buf)
				line := strings.TrimRight(string(buf[:n]), "\r\n")
				f.commands = append(f.commands, line)
				_, _ = c.Write([]byte(f.reply(line)))
			}(conn)
		}
	}()
	return path
}

func (f *fakeDaemon) reply(line string) string {
	if f.refuse != "" && strings.HasPrefix(line, f.refuse) {
		f.refuse = ""
		return "err scripted-refusal\n"
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "err empty\n"
	}
	switch fields[0] {
	case "stat":
		return fmt.Sprintf("epoch=%d accounts=%d resolver=1 counts=0\nok\n", f.epoch, len(f.accounts))
	case "usage":
		if len(fields) != 2 {
			return ""
		}
		a, ok := f.accounts[fields[1]]
		if !ok {
			return "err no-account\n"
		}
		return fmt.Sprintf("account %s %d %d %d %d\nok 1\n", fields[1], a.granted, a.in, a.out, a.until)
	case "check":
		if len(fields) != 2 {
			return ""
		}
		for name, a := range f.accounts {
			for _, m := range a.members {
				if m == fields[1] {
					return fmt.Sprintf("ok member %s v4\n", name)
				}
			}
		}
		return "ok free v4\n"
	case "put":
		if len(fields) < 6 {
			return "err usage\n"
		}
		var g, in, out uint64
		if _, err := fmt.Sscanf(fields[2], "%d", &g); err != nil {
			return "err number\n"
		}
		_, _ = fmt.Sscanf(fields[3], "%d", &in)
		_, _ = fmt.Sscanf(fields[4], "%d", &out)
		var members []string
		if fields[5] != "-" {
			members = strings.Split(fields[5], ",")
		}
		var until int64
		if len(fields) == 7 {
			_, _ = fmt.Sscanf(fields[6], "%d", &until)
		}
		a, ok := f.accounts[fields[1]]
		if !ok {
			a = &fakeAccount{}
			f.accounts[fields[1]] = a
		}
		// The daemon's documented rule: raise numbers, REPLACE members, and an
		// end only moves later.
		if g > a.granted {
			a.granted = g
		}
		if in > a.in {
			a.in = in
		}
		if out > a.out {
			a.out = out
		}
		if len(members) > 0 {
			a.members = members
		}
		if until > a.until {
			a.until = until
		}
		var b strings.Builder
		for i, m := range a.members {
			if i > 0 {
				b.WriteString(" ")
			}
			fmt.Fprintf(&b, "%s=v4", m)
		}
		return fmt.Sprintf("ok %s\n", b.String())
	case "grant":
		if len(fields) != 3 {
			return "err usage\n"
		}
		a, ok := f.accounts[fields[1]]
		if !ok {
			return "err no-account\n"
		}
		var g uint64
		_, _ = fmt.Sscanf(fields[2], "%d", &g)
		if g > a.granted {
			a.granted = g
		}
		return fmt.Sprintf("ok %d\n", a.granted)
	case "until":
		if len(fields) != 3 {
			return "err usage\n"
		}
		a, ok := f.accounts[fields[1]]
		if !ok {
			return "err no-account\n"
		}
		var u int64
		_, _ = fmt.Sscanf(fields[2], "%d", &u)
		if u == 0 {
			return "err until-cannot-clear\n"
		}
		// Only later, never earlier.
		if u <= a.until {
			return "err until-not-later\n"
		}
		a.until = u
		return "ok\n"
	case "members":
		if len(fields) != 3 {
			return "err usage\n"
		}
		a, ok := f.accounts[fields[1]]
		if !ok {
			return "err no-account\n"
		}
		if fields[2] == "-" {
			a.members = nil
		} else {
			a.members = strings.Split(fields[2], ",")
		}
		return "ok\n"
	case "drop":
		if len(fields) != 2 {
			return "err usage\n"
		}
		if _, ok := f.accounts[fields[1]]; !ok {
			return "err no-account\n"
		}
		delete(f.accounts, fields[1])
		return "ok\n"
	}
	return "err unknown\n"
}

// --- the client's own behaviour ---

func TestControlSocketParsesUsage(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("sale-1", 5000, []string{"fd11:2233::1"}, time.Unix(1_900_000_000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	acct, err := c.Usage("sale-1")
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if acct.Granted != 5000 {
		t.Fatalf("granted = %d, want 5000", acct.Granted)
	}
	if !acct.HasUntil || acct.Until.Unix() != 1_900_000_000 {
		t.Fatalf("until = %v (has=%v), want 1900000000", acct.Until, acct.HasUntil)
	}
}

// A missing account must not look like an empty one. The difference decides
// whether the customer is owed access or was never granted any.
func TestMissingAccountIsARefusalNotAZero(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	_, err := c.Usage("never-sold")
	if !errors.Is(err, ErrControlRefused) {
		t.Fatalf("usage of an unknown account = %v, want ErrControlRefused", err)
	}
	var refusal ControlRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("refusal is not a ControlRefusal: %T", err)
	}
	if refusal.Reason != "no-account" {
		t.Fatalf("reason = %q, want the daemon's own words", refusal.Reason)
	}
}

// Put on a zeroed member list would carry nobody, which is the shape of "took
// the money and carried nothing". The client refuses it before the wire.
func TestPutRefusesAnEmptyMemberList(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Put("sale-1", 5000, 0, 0, nil, time.Time{}); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("put with no members = %v, want ErrControlRefused", err)
	}
	if len(f.commands) != 0 {
		t.Fatalf("the client sent %v; nothing should have reached the daemon", f.commands)
	}
}

// THE HAZARD. `put` replaces the member list, so a top-up through it silently
// drops everyone but the one address it names. A gate must top up with `grant`,
// which cannot touch members.
func TestTopUpWithGrantDoesNotDropOtherMembers(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("shared", 1000, []string{"fd11::1", "fd11::2"}, time.Time{}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := c.Grant("shared", 3000); err != nil {
		t.Fatalf("grant: %v", err)
	}

	got := strings.Join(f.accounts["shared"].members, ",")
	if got != "fd11::1,fd11::2" {
		t.Fatalf("members after a top-up = %q, want both kept — grant must not touch members", got)
	}
	if f.accounts["shared"].granted != 3000 {
		t.Fatalf("granted = %d, want 3000", f.accounts["shared"].granted)
	}
}

// And the counterexample, so the hazard is pinned rather than merely described:
// the same top-up through Put DOES drop a member.
func TestPutWouldDropOtherMembersWhichIsWhyGrantExists(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("shared", 1000, []string{"fd11::1", "fd11::2"}, time.Time{}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := c.Put("shared", 3000, 0, 0, []string{"fd11::1"}, time.Time{}); err != nil {
		t.Fatalf("put: %v", err)
	}
	got := strings.Join(f.accounts["shared"].members, ",")
	if got != "fd11::1" {
		t.Fatalf("members = %q; the daemon is supposed to REPLACE on put, so this test is asserting the hazard is real", got)
	}
}

// drop deletes immediately and usage then refuses, so the final figures must be
// read first. SettleAndDrop is the one call that gets the order right.
func TestSettleAndDropReadsBeforeDeleting(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("sale-1", 5000, []string{"fd11::1"}, time.Time{}); err != nil {
		t.Fatalf("create: %v", err)
	}
	f.accounts["sale-1"].in = 3000
	f.accounts["sale-1"].out = 500

	acct, err := c.SettleAndDrop("sale-1")
	if err != nil {
		t.Fatalf("settle and drop: %v", err)
	}
	if acct.UsedIn != 3000 || acct.UsedOut != 500 {
		t.Fatalf("final figures = %d/%d, want 3000/500 — they must survive the drop", acct.UsedIn, acct.UsedOut)
	}
	if _, ok := f.accounts["sale-1"]; ok {
		t.Fatalf("the account was not dropped")
	}
	if _, err := c.Usage("sale-1"); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("usage after drop = %v, want a refusal", err)
	}
}

// If the read fails, nothing is dropped. An orphaned account is an operator
// problem; a lost final figure is the customer's.
func TestSettleAndDropLeavesTheAccountWhenTheReadFails(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("sale-1", 5000, []string{"fd11::1"}, time.Time{}); err != nil {
		t.Fatalf("create: %v", err)
	}
	f.refuse = "usage"

	if _, err := c.SettleAndDrop("sale-1"); err == nil {
		t.Fatalf("settle and drop succeeded despite the read failing")
	}
	if _, ok := f.accounts["sale-1"]; !ok {
		t.Fatalf("the account was dropped even though its figures were never read")
	}
}

// The daemon forgets accounts on restart and says so with a new epoch. A gate
// that ignores this double-charges or strands a paying customer.
func TestEpochChangesWhenTheDaemonRestarts(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	first, err := c.Epoch()
	if err != nil {
		t.Fatalf("epoch: %v", err)
	}
	if err := c.Create("sale-1", 5000, []string{"fd11::1"}, time.Time{}); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Restart: accounts gone, epoch moved.
	f.accounts = map[string]*fakeAccount{}
	f.epoch = 8
	second, err := c.Epoch()
	if err != nil {
		t.Fatalf("epoch after restart: %v", err)
	}
	if second == first {
		t.Fatalf("epoch did not move across a restart (%d); the gate would trust a forgotten account", second)
	}
	if _, err := c.Usage("sale-1"); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("usage of an account the daemon forgot = %v, want a refusal the gate can act on", err)
	}
}

// ExtendEnd cannot shorten. Pretending otherwise would tell a caller it ended a
// session that is still running.
func TestExtendEndRefusesToStandInForShortening(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("sale-1", 5000, []string{"fd11::1"}, time.Unix(1_900_000_000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := c.ExtendEnd("sale-1", time.Time{}); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("ExtendEnd with a zero time = %v, want a refusal (use ShortenEnd)", err)
	}
	if err := c.ExtendEnd("sale-1", time.Unix(1_800_000_000, 0)); err == nil {
		t.Fatalf("the daemon accepted an earlier end; if this ever changes, ShortenEnd's workaround can go")
	}
}

// The verdict a gate must read before quoting: a member with no v4 is a phone
// that pays and is carried for nothing.
func TestCheckReportsV4Collision(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("sale-1", 5000, []string{"fd11::1"}, time.Time{}); err != nil {
		t.Fatalf("create: %v", err)
	}
	v, err := c.Check("fd11::1")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if v.Kind != "member" || v.Account != "sale-1" || !v.HasV4() {
		t.Fatalf("check = %+v, want member sale-1 with v4", v)
	}

	// The daemon's no4 verdict is the one that must stop a sale.
	f.accounts["sale-1"].members = []string{"fd11::1"}
	if v := (CheckVerdict{V4: "no4"}); v.HasV4() {
		t.Fatalf("a no4 verdict must not read as v4 — that sale would carry nothing")
	}
}

func TestUnreachableSocketIsUnavailableNotRefused(t *testing.T) {
	c := ControlSocket{Path: filepath.Join(t.TempDir(), "nope.sock")}
	if _, err := c.Epoch(); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("a missing socket = %v, want ErrControlUnavailable", err)
	}
}

func TestTruncatedReplyIsNotTreatedAsSuccess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "control.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		// Data, then close with no verdict line: a foreign or dying service.
		_, _ = conn.Write([]byte("account sale-1 5000 0 0 0\n"))
		_ = conn.Close()
	}()

	c := ControlSocket{Path: path}
	if _, err := c.Usage("sale-1"); !errors.Is(err, ErrControlReply) {
		t.Fatalf("a reply with no verdict = %v, want ErrControlReply", err)
	}
}

func TestCommandCannotSmuggleASecondLine(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Grant("sale-1\nusage", 1); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("a command carrying a newline = %v, want a refusal", err)
	}
	if len(f.commands) != 0 {
		t.Fatalf("the injected second line reached the daemon: %v", f.commands)
	}
}

// The daemon cannot bring an end forward, and the client must not imply it can.
// This is the constraint a gate has to design around: ending a session early is
// the gate's job, done by dropping the account, never by asking the exit.
func TestAnEndCannotBeShortened(t *testing.T) {
	if (ControlSocket{}).CanEndBeShortened() {
		t.Fatalf("the daemon has no command that shortens an end; claiming otherwise would " +
			"tell a customer their session ended while the exit still carries them")
	}

	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	end := time.Unix(1_900_000_000, 0)
	if err := c.Create("sale-1", 5000, []string{"fd11::1"}, end); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Both routes the daemon offers refuse an earlier end, which is what makes
	// the gate responsible for it.
	earlier := time.Unix(1_800_000_000, 0)
	if err := c.ExtendEnd("sale-1", earlier); err == nil {
		t.Fatalf("`until` accepted an earlier end; if the daemon ever allows that, this changes")
	}
	if err := c.Put("sale-1", 5000, 0, 0, []string{"fd11::1"}, earlier); err != nil {
		t.Fatalf("put: %v", err)
	}
	if got := f.accounts["sale-1"].until; got != end.Unix() {
		t.Fatalf("until = %d, want the original %d — put must not shorten either", got, end.Unix())
	}
}

// Extending is the direction that does work, and it must not disturb the
// counters or the member list on the way.
func TestExtendingAnEndKeepsCountersAndMembers(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("sale-1", 5000, []string{"fd11::1", "fd11::2"}, time.Unix(1_800_000_000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	f.accounts["sale-1"].in = 700
	later := time.Unix(1_900_000_000, 0)
	if err := c.ExtendEnd("sale-1", later); err != nil {
		t.Fatalf("extend: %v", err)
	}
	a := f.accounts["sale-1"]
	if a.until != later.Unix() {
		t.Fatalf("until = %d, want %d", a.until, later.Unix())
	}
	if a.in != 700 || a.granted != 5000 {
		t.Fatalf("counters = %d/%d, want 700/5000 untouched", a.in, a.granted)
	}
	if got := strings.Join(a.members, ","); got != "fd11::1,fd11::2" {
		t.Fatalf("members = %q, want both kept", got)
	}
}

// SetMembers is the safe half of what put does: replace the list, leave the
// counters and the end alone.
func TestSetMembersKeepsCountersAndEnd(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}

	if err := c.Create("sale-1", 5000, []string{"fd11::1"}, time.Unix(1_900_000_000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	f.accounts["sale-1"].in = 700

	if err := c.SetMembers("sale-1", []string{"fd11::1", "fd11::2"}); err != nil {
		t.Fatalf("set members: %v", err)
	}
	a := f.accounts["sale-1"]
	if got := strings.Join(a.members, ","); got != "fd11::1,fd11::2" {
		t.Fatalf("members = %q", got)
	}
	if a.in != 700 {
		t.Fatalf("used_in = %d, want 700 kept", a.in)
	}
	if a.until != 1_900_000_000 {
		t.Fatalf("until = %d, want the end kept", a.until)
	}
	if a.granted != 5000 {
		t.Fatalf("granted = %d, want kept", a.granted)
	}
}

func TestSetMembersRefusesAnEmptyList(t *testing.T) {
	f := newFakeDaemon()
	path := f.serve(t)
	c := ControlSocket{Path: path}
	if err := c.SetMembers("sale-1", nil); !errors.Is(err, ErrControlRefused) {
		t.Fatalf("empty member list = %v, want a refusal", err)
	}
	if len(f.commands) != 0 {
		t.Fatalf("the empty list reached the daemon: %v", f.commands)
	}
}

func TestRemainingSaturatesAtZero(t *testing.T) {
	a := Account{Granted: 1000, UsedIn: 900, UsedOut: 100}
	if got := a.Used(); got != 1000 {
		t.Fatalf("used = %d, want 1000", got)
	}
	if got := a.Remaining(); got != 0 {
		t.Fatalf("remaining = %d, want 0 at the boundary", got)
	}
	over := Account{Granted: 10, UsedIn: 500}
	if got := over.Remaining(); got != 0 {
		t.Fatalf("remaining over budget = %d, want 0, not a wrap", got)
	}
}
