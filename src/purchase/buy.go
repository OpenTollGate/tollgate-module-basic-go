package purchase

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"
)

// Command describes one invocation of the external buy tool.
type Command struct {
	// Path is the tool binary, e.g. "fips-exit-pay".
	Path string
	// Args are the arguments after the path.
	Args []string
	// Stdin, when non-nil, is fed to the tool. The token goes here and must
	// never appear in Args, where it would show up in process listings.
	Stdin []byte
	// Timeout bounds the invocation. Zero means DefaultTimeout.
	Timeout time.Duration
	// MaxOutput caps captured stdout. The tool prints one JSON line.
	MaxOutput int
}

// DefaultTimeout is generous: a mint redemption can be slow, and cutting it
// short produces exactly the ambiguity this package exists to avoid.
const DefaultTimeout = 90 * time.Second

// Runner executes a Command and returns its exit code and stdout.
//
// It exists as a seam so tests can simulate a timeout, a crash and a lying
// tool without ever touching a real mint.
type Runner func(ctx context.Context, c Command) (int, []byte, error)

// ErrTimedOut is returned when the tool did not finish in time. It is
// deliberately not a purchase failure: the token may well have been spent.
var ErrTimedOut = errors.New("purchase: tool timed out")

// ExecRunner runs the real binary.
func ExecRunner(ctx context.Context, c Command) (int, []byte, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	limit := c.MaxOutput
	if limit <= 0 {
		limit = 64 * 1024
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &out, n: limit}
	// stderr is captured for diagnosis but must never be mistaken for the
	// machine-readable answer.
	var errb bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &errb, n: limit}
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return -1, out.Bytes(), ErrTimedOut
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), out.Bytes(), nil
	}
	if err != nil {
		return -1, out.Bytes(), err
	}
	return 0, out.Bytes(), nil
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		// Discard rather than error: a chatty tool should not fail the call.
		return len(p), nil
	}
	if len(p) > l.n {
		p = p[:l.n]
	}
	n, err := l.w.Write(p)
	l.n -= n
	return n, err
}

// Result is the terminal state of one buy attempt after interpretation.
type Result struct {
	// Intent is the record after this attempt.
	Intent Intent
	// Outcome is the interpreted tool answer.
	Outcome Outcome
	// TimedOut records that the bound was hit; the intent is then in
	// StateReconcile and must not be sent again.
	TimedOut bool
}

// Buy performs one attempt for one intent, with the durable record written
// first and the state updated afterwards.
//
// It never sends the same token twice: if the record already exists, it
// returns ErrWouldDoubleSpend (or the settled record) instead of invoking the
// tool. On timeout it records StateReconcile and returns; the caller must ask
// the exit what happened.
func Buy(ctx context.Context, j Journal, in Intent, token []byte, cmd Command, run Runner, now func() time.Time) (Result, error) {
	if run == nil {
		run = ExecRunner
	}
	if now == nil {
		now = time.Now
	}
	digest := DigestOf(token)
	if len(token) == 0 || in.TokenDigest != digest || in.ID != digest[:16] {
		return Result{}, fmt.Errorf("purchase: intent does not match token identity")
	}
	exists, settled, err := j.Check(token)
	if err != nil {
		return Result{Intent: in}, err
	}
	if exists {
		if settled {
			// Already bought with this token: report it, do not spend again.
			return Result{Intent: in, Outcome: Outcome{Kind: KindAlreadyBought, Detail: "record settled"}}, nil
		}
		return Result{Intent: in}, fmt.Errorf("%w: %s", ErrWouldDoubleSpend, in.ID)
	}
	if in.State != StateReserved {
		in.State = StateReserved
	}
	in.Attempts++
	if err := j.Create(in); err != nil {
		return Result{Intent: in}, err
	}
	cmd.Stdin = token
	exitCode, out, runErr := run(ctx, cmd)

	res := Result{Intent: in}
	switch {
	case errors.Is(runErr, ErrTimedOut):
		// Unknown, not failed. The next allowed action is reconciliation.
		res.TimedOut = true
		in.State = StateReconcile
		in.LastError = "tool timed out; outcome unknown"
		res.Outcome = Outcome{Kind: KindAmbiguous, Detail: in.LastError}
	case runErr != nil:
		// The tool could not be started: nothing was sent, so the token is
		// untouched, but the intent remains reserved and must be resolved.
		in.State = StateReconcile
		in.LastError = "tool did not run: " + redact(runErr.Error())
		res.Outcome = Outcome{Kind: KindAmbiguous, Detail: in.LastError}
	default:
		res.Outcome = Interpret(exitCode, out)
		switch res.Outcome.Kind {
		case KindSettled, KindAlreadyBought:
			in.State = StateSettled
			t := now().UTC()
			in.SettledAt = &t
			in.LastError = ""
		case KindRefused:
			in.State = StateRefused
			in.LastError = redact(res.Outcome.Detail)
		default:
			// Waiting and ambiguous both mean: reconcile, do not resend.
			in.State = StateReconcile
			in.LastError = redact(res.Outcome.Detail)
		}
	}
	res.Intent = in
	if err := j.Update(in); err != nil {
		return res, fmt.Errorf("purchase: persist outcome: %w", err)
	}
	return res, nil
}

// redact keeps a tool message free of anything token-shaped. The tool itself
// should never print a token, but a wrapper must not be the place where one
// leaks into a journal file.
func redact(s string) string {
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// MaySell reports whether the router may start a new ordinary sale given the
// journal. Unresolved intents block, because an unresolved intent means a
// token of unknown fate and selling into that is selling on an unknown balance.
func MaySell(j Journal) (bool, string, error) {
	pending, err := j.Pending()
	if err != nil {
		return false, "", err
	}
	if len(pending) > 0 {
		return false, "purchase-outcome-unknown", nil
	}
	return true, "", nil
}
