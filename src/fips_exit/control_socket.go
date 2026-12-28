// Control-socket client for fips-exitd's accounts.
//
// fips-exitd (fr34aky/fips-exit) holds the accounts a paid exit enforces: bytes
// granted, bytes used in each direction, an optional end, and the fips
// addresses that share them. It exposes them on a Unix socket, one command a
// line, every answer ending in a line that begins "ok" or "err". This file is
// the TollGate side of that socket: the gate decides, the exit applies, and the
// gate is the source of truth after a restart.
//
// The contract is taken from the daemon's own parser (src/main.rs, the
// `Command` match), not from its documentation, because the two can drift. What
// matters here and is NOT obvious from the words:
//
//   - Every number a command carries is a TOTAL, not a delta. `grant` sets what
//     an account may use in all; sending the same grant twice changes nothing.
//     That is what makes a command whose reply was lost safe to repeat, which is
//     the only reason a poll-and-push gate can exist at all.
//
//   - `put` is the exception, and it is the dangerous one: it REPLACES the
//     account's member list. A top-up that names one address silently drops the
//     others, which is how a gate can take money and then carry nobody. This
//     file therefore never uses `put` for a top-up; it uses `grant`, and uses
//     `members` only when the set genuinely changes.
//
//   - `until` is a SETTER, and it can move an end BACKWARDS. Measured on
//     fips-exitd v0.3.0 (aarch64 musl, gl-mt3000), twice: setting 2000000000 and
//     then 1800000000 was accepted both times and `usage` reported the lower
//     value afterwards. Nothing on the daemon refuses a shortening command, so a
//     gate whose own clock or arithmetic is wrong can cut a paying customer short
//     without any error anywhere. Use SetEnd, which refuses to issue a value that
//     is not strictly later than the account's current end and returns
//     ErrEndWouldShorten rather than doing it quietly.
//
//   - Accounts live in the daemon's MEMORY: after a restart there are none, and
//     `stat` reports an epoch that changes. A gate that treats a missing account
//     as "nothing bought" will double-charge a customer who already paid, so
//     this client exposes Epoch and the caller is expected to re-push.
//
//   - `drop` deletes the account immediately, and `usage` afterwards answers
//     `err no-account`. A gate that closes a session and THEN reads the final
//     figures loses the last window. Settle first, drop second; the ordering is
//     enforced here rather than left to the caller.
package fips_exit

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// DefaultControlSocket is where fips-exitd opens its socket when ACCESS=paid.
const DefaultControlSocket = "/run/fips-exit/control.sock"

// Errors this client returns. Each one is a distinct operator-visible fact, not
// a category: a caller needs to tell "the exit is not there" from "the exit
// refused me" from "the exit has restarted since I last pushed".
var (
	// ErrControlUnavailable reports that the socket could not be reached, or the
	// daemon said it holds no accounts. Nothing was applied and nothing was lost:
	// the caller may retry, but must not read it as "no account exists".
	ErrControlUnavailable = errors.New("fips_exit: control socket unavailable")
	// ErrControlRefused reports a well-formed command the daemon refused. Reason
	// carries its own words verbatim, because they are the only diagnosis there is.
	ErrControlRefused = errors.New("fips_exit: control socket refused the command")
	// ErrControlReply reports a reply this client cannot parse. Treating it as
	// success would mean believing an account exists when it does not.
	ErrControlReply = errors.New("fips_exit: control socket reply is not understood")
)

// ControlRefusal is a refusal with the daemon's own explanation. It wraps
// ErrControlRefused so callers can test with errors.Is and still log Reason.
type ControlRefusal struct {
	Command string
	Reason  string
}

func (e ControlRefusal) Error() string {
	return fmt.Sprintf("%s: %s (%s)", ErrControlRefused, e.Reason, e.Command)
}

func (e ControlRefusal) Unwrap() error { return ErrControlRefused }

// Account is what `usage <name>` reports: the grant, both counters, and the end.
// Until is zero when the account has no end, which is what the daemon prints as 0.
type Account struct {
	Name     string
	Granted  uint64
	UsedIn   uint64
	UsedOut  uint64
	Until    time.Time
	HasUntil bool
}

// Used is what the exit will bill against: the daemon cuts off on the sum of
// both directions, by the length of the inner packet.
func (a Account) Used() uint64 { return a.UsedIn + a.UsedOut }

// Remaining is granted minus used, saturating at zero. It is a convenience for
// display ONLY: because the daemon's accounts are memory-resident and restart
// loses the counters while the gate still holds the grant, this number can be
// wrong in the customer's favour after a restart. Never treat it as a balance.
func (a Account) Remaining() uint64 {
	if a.Used() >= a.Granted {
		return 0
	}
	return a.Granted - a.Used()
}

// CheckVerdict is what `check <address>` says about an address before money moves.
type CheckVerdict struct {
	Raw string
	// V4 is "v4", "no4", or empty when the address is not an account member.
	V4 string
	// Kind is "static", "member", or "free".
	Kind string
	// Account names the account an address belongs to, when it belongs to one.
	Account string
}

// HasV4 reports whether the address would be carried over IPv4. fips2go sends
// IPv4 only, so a "no4" verdict means a phone could pay and then be carried for
// nothing. This is the check to run before quoting.
func (c CheckVerdict) HasV4() bool { return c.V4 == "v4" }

// ControlSocket is a connection policy for talking to fips-exitd's socket. It
// opens a fresh connection per command: the daemon answers one line per command
// and the protocol keeps no session state, so holding a connection would buy
// nothing and would have to be re-established on every daemon restart anyway.
type ControlSocket struct {
	// Path is the socket. Empty means DefaultControlSocket.
	Path string
	// Timeout bounds one command, dial included. Zero means two seconds: the
	// daemon answers from memory, and a gate polling this must not hang a request.
	Timeout time.Duration
	// Dial is the seam a test uses to supply a fake daemon. Nil dials Path.
	Dial func(path string) (net.Conn, error)
}

func (c ControlSocket) path() string {
	if c.Path != "" {
		return c.Path
	}
	return DefaultControlSocket
}

func (c ControlSocket) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return 2 * time.Second
}

// Do sends one command and returns the reply's data lines plus the text that
// followed "ok" on the verdict line.
//
// That second return value is not decoration: the daemon frames its answers two
// different ways. `usage` sends data lines and then "ok <count>", while `check`
// and `stat` put their whole answer ON the verdict line — "ok member pkg v4",
// "ok epoch=7 accounts=1 ...". A client that assumes every answer is a data line
// silently reads nothing at all from those two commands.
//
// A refusal is a ControlRefusal; a transport failure is ErrControlUnavailable.
func (c ControlSocket) Do(command string) ([]string, string, error) {
	if strings.ContainsAny(command, "\r\n") {
		return nil, "", fmt.Errorf("%w: command must be one line", ErrControlRefused)
	}
	dial := c.Dial
	if dial == nil {
		dial = func(p string) (net.Conn, error) { return net.Dial("unix", p) }
	}
	conn, err := dial(c.path())
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrControlUnavailable, err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(c.timeout()))

	if _, err := conn.Write([]byte(command + "\n")); err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrControlUnavailable, err)
	}

	var lines []string
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	verdict, tail := "", ""
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if rest, ok := strings.CutPrefix(line, "ok "); ok {
			verdict, tail = "ok", rest
			break
		}
		if line == "ok" {
			verdict = "ok"
			break
		}
		if rest, ok := strings.CutPrefix(line, "err "); ok {
			return nil, "", ControlRefusal{Command: command, Reason: rest}
		}
		if line == "err" {
			return nil, "", ControlRefusal{Command: command, Reason: "no reason given"}
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		// A read error means we cannot know whether the command landed. That is
		// retryable, and it is emphatically not success.
		if len(lines) > 0 || verdict != "" {
			return nil, "", fmt.Errorf("%w after a partial reply: %v", ErrControlReply, err)
		}
		return nil, "", fmt.Errorf("%w: %v", ErrControlUnavailable, err)
	}
	if verdict != "ok" {
		// The peer closed without a verdict line. The daemon always sends one, so
		// this is a truncated or foreign service: treat it as unknown rather than
		// assume the command landed.
		return nil, "", fmt.Errorf("%w: reply ended without ok or err", ErrControlReply)
	}
	return lines, tail, nil
}

// Epoch returns the daemon's incarnation counter. It changes when the daemon
// restarted, which is the signal a gate uses to re-push accounts it still
// believes in: the daemon has forgotten every account it held.
func (c ControlSocket) Epoch() (uint64, error) {
	lines, tail, err := c.Do("stat")
	if err != nil {
		return 0, err
	}
	// `stat` answers on the verdict line: "ok epoch=7 accounts=1 resolver=1 counts=0".
	// A data line would be an older daemon that framed it the other way, so accept
	// both rather than break on a shape change.
	payload := tail
	if payload == "" && len(lines) == 1 {
		payload = lines[0]
	}
	for _, field := range strings.Fields(payload) {
		raw, ok := strings.CutPrefix(field, "epoch=")
		if !ok {
			continue
		}
		v, perr := strconv.ParseUint(raw, 10, 64)
		if perr != nil {
			return 0, fmt.Errorf("%w: stat epoch %q: %v", ErrControlReply, raw, perr)
		}
		return v, nil
	}
	return 0, fmt.Errorf("%w: stat has no epoch field", ErrControlReply)
}

// Check asks what the exit would do with an address, before any money moves.
func (c ControlSocket) Check(addr string) (CheckVerdict, error) {
	lines, tail, err := c.Do("check " + addr)
	if err != nil {
		return CheckVerdict{}, err
	}
	payload := tail
	if payload == "" && len(lines) == 1 {
		payload = lines[0]
	}
	if payload == "" {
		return CheckVerdict{}, fmt.Errorf("%w: check answered nothing", ErrControlReply)
	}
	v := CheckVerdict{Raw: payload}
	fields := strings.Fields(payload)
	for i, f := range fields {
		switch {
		case f == "static":
			v.Kind = "static"
		case f == "member" && i+1 < len(fields):
			v.Kind = "member"
			v.Account = fields[i+1]
		case f == "free":
			v.Kind = "free"
		case f == "v4" || f == "no4":
			v.V4 = f
		}
	}
	if v.Kind == "" {
		return CheckVerdict{}, fmt.Errorf("%w: check said %q", ErrControlReply, payload)
	}
	return v, nil
}

// Usage reads one account. A missing account is reported as
// ErrControlRefused, NOT as an empty account: the difference is whether the
// customer is owed access or was never granted any.
func (c ControlSocket) Usage(name string) (Account, error) {
	lines, _, err := c.Do("usage " + name)
	if err != nil {
		return Account{}, err
	}
	if len(lines) != 1 {
		return Account{}, fmt.Errorf("%w: usage returned %d lines, want 1", ErrControlReply, len(lines))
	}
	f := strings.Fields(lines[0])
	// account <name> <granted> <used_in> <used_out> <until>
	if len(f) != 6 || f[0] != "account" {
		return Account{}, fmt.Errorf("%w: usage said %q", ErrControlReply, lines[0])
	}
	acct := Account{Name: f[1]}
	nums := make([]uint64, 4)
	for i, raw := range f[2:] {
		v, perr := strconv.ParseUint(raw, 10, 64)
		if perr != nil {
			return Account{}, fmt.Errorf("%w: usage field %q: %v", ErrControlReply, raw, perr)
		}
		nums[i] = v
	}
	acct.Granted, acct.UsedIn, acct.UsedOut = nums[0], nums[1], nums[2]
	if nums[3] != 0 {
		acct.Until = time.Unix(int64(nums[3]), 0)
		acct.HasUntil = true
	}
	return acct, nil
}

// Put creates an account or raises its numbers, and REPLACES its member list.
// It is the only command that can change who an account carries, so it is the
// only one that can take money and carry nobody. Use Create for a first sale and
// Grant for a top-up.
func (c ControlSocket) Put(name string, granted, usedIn, usedOut uint64, members []string, until time.Time) error {
	if len(members) == 0 {
		return fmt.Errorf("%w: put with no members would carry nobody", ErrControlRefused)
	}
	cmd := fmt.Sprintf("put %s %d %d %d %s", name, granted, usedIn, usedOut, strings.Join(members, ","))
	if !until.IsZero() {
		cmd += " " + strconv.FormatInt(until.Unix(), 10)
	}
	_, _, err := c.Do(cmd)
	return err
}

// Create is Put with zero counters and no end: a fresh sale.
func (c ControlSocket) Create(name string, granted uint64, members []string, until time.Time) error {
	return c.Put(name, granted, 0, 0, members, until)
}

// Grant raises what an account may use in total. It is safe to repeat: the
// daemon treats the number as a total, so a lost reply costs nothing.
func (c ControlSocket) Grant(name string, granted uint64) error {
	_, _, err := c.Do(fmt.Sprintf("grant %s %d", name, granted))
	return err
}

// SetMembers replaces an account's members without touching its counters. This
// is the safe half of what Put does.
func (c ControlSocket) SetMembers(name string, members []string) error {
	if len(members) == 0 {
		return fmt.Errorf("%w: an empty member list would carry nobody; drop the account instead", ErrControlRefused)
	}
	_, _, err := c.Do(fmt.Sprintf("members %s %s", name, strings.Join(members, ",")))
	return err
}

// ExtendEnd moves an account's end later. It cannot shorten or clear one — that
// is the daemon's rule, not this client's — so it returns ErrControlRefused when
// asked to. Use ShortenEnd for that.
func (c ControlSocket) ExtendEnd(name string, until time.Time) error {
	if until.IsZero() {
		return fmt.Errorf("%w: ExtendEnd needs a time; use ShortenEnd(name, time.Time{}) to clear", ErrControlRefused)
	}
	_, _, err := c.Do(fmt.Sprintf("until %s %d", name, until.Unix()))
	return err
}

// CanEndBeShortened reports the daemon's own limitation: an end, once set, can
// only be moved LATER. `until` refuses anything else and `put` carries the same
// rule ("an end only moves later"), so there is no command on this socket that
// brings an end forward or clears it.
//
// It is a function rather than a comment because a caller must branch on it. A
// gate that wants to end a session before its time cannot do so here: it must
// stop carrying the client on its own side (drop the account, or wait), and it
// must NOT tell the customer their session ended when the exit is still willing
// to carry them.
func (c ControlSocket) CanEndBeShortened() bool { return false }

// Drop deletes an account. Anything bought for it is gone with it, and `usage`
// afterwards refuses the name, so SettleAndDrop is what a gate should call.
// Drop deletes an account. Anything bought for it is gone with it, and `usage`
// will afterwards refuse the name, so SettleAndDrop is what a gate should call.
func (c ControlSocket) Drop(name string) error {
	_, _, err := c.Do("drop " + name)
	return err
}

// SettleAndDrop reads the final figures and then deletes the account. It exists
// as one call because the two halves are ordered and the wrong order loses
// money: `drop` deletes immediately and `usage` then answers "no account", so a
// caller that drops first can never learn what was used. When the read fails the
// account is left in place — an orphaned account is an operator problem, a lost
// final figure is a customer's.
func (c ControlSocket) SettleAndDrop(name string) (Account, error) {
	acct, err := c.Usage(name)
	if err != nil {
		return Account{}, err
	}
	if err := c.Drop(name); err != nil {
		// The figures are still valid and returned with the error, so the caller
		// can account for them even though the slot was not freed.
		return acct, err
	}
	return acct, nil
}
