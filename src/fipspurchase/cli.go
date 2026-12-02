package fipspurchase

// The buy tool's machine-readable contract, as read from the shipped source
// (fr34aky/fips-exit, payd/client/src/lib.rs and payd/client/src/show.rs) rather
// than from its prose:
//
//   - exit codes are constants: DONE=0, FAILED=1, USAGE=2, WAITING=3
//   - `--json` is accepted for terms, buy, order, package, key; it prints the
//     exit's own answer, one JSON value per line, as plain ASCII with non-ASCII
//     characters \u-escaped so a hostile exit cannot move the cursor
//   - a successful token purchase prints an object with:
//     "paid_sat" (u64), "fee_sat" (u64), "again" (bool), "package":{"id":...},
//     and optionally "key" (64 hex) and "added" (bool)
//   - `again: true` means THIS TOKEN BOUGHT IT BEFORE. That is the reconciliation
//     signal: the answer was lost on a previous attempt, the token was already
//     spent, and the exit is telling us so instead of charging twice.
//   - an undecided answer is code 3 with a message that says to run the same
//     command again with the same token, because it is the same purchase.
//
// Nothing here is invented; each field named above exists in that source.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ErrUnexpectedOutput is returned when the tool's answer cannot be read as the
// contract describes. It is never treated as success.
var ErrUnexpectedOutput = errors.New("fipspurchase: unreadable tool output")

// Bought is the part of a successful purchase answer this package relies on.
type Bought struct {
	PaidSat int64  `json:"paid_sat"`
	FeeSat  int64  `json:"fee_sat"`
	Again   bool   `json:"again"`
	Added   bool   `json:"added"`
	Key     string `json:"key"`
	Package struct {
		ID string `json:"id"`
	} `json:"package"`
}

// Result is what one invocation told us, after classification.
type Result struct {
	Outcome Outcome
	// Bought is set only for a parsed successful answer.
	Bought *Bought
	// AlreadyBought is true when the tool reported `again: true`: the token was
	// spent by an earlier attempt whose answer was lost.
	AlreadyBought bool
	// Said is the tool's own message, for a human. Never interpreted as truth
	// about money.
	Said string
}

// Runner invokes the buy tool. It exists so the invocation can be replaced in
// tests without a binary, and so a different buyer can be dropped in when a
// shared spec lands.
type Runner interface {
	// Buy runs one purchase attempt and returns its raw exit code, stdout and
	// stderr. It must not retry: retrying is Reconcile's decision, not the
	// transport's.
	Buy(ctx context.Context, args []string, token string) (exitCode int, stdout, stderr string, err error)
}

// ExecRunner runs the real binary.
type ExecRunner struct {
	Path string
}

// Buy implements Runner. The exact token bytes travel on stdin, never argv.
// Diagnostics are redacted: a child can echo its bearer input on either stream.
func (r ExecRunner) Buy(ctx context.Context, args []string, token string) (int, string, string, error) {
	if r.Path == "" {
		return 0, "", "", fmt.Errorf("fipspurchase: no tool path")
	}
	if strings.TrimSpace(token) == "" {
		return -1, "", "", errors.New("fipspurchase: token unavailable")
	}
	for _, arg := range args {
		if strings.Contains(arg, token) {
			return -1, "", "", errors.New("fipspurchase: token forbidden in argv")
		}
	}
	cmd := exec.CommandContext(ctx, r.Path, args...)
	cmd.Stdin = strings.NewReader(token)
	// Bound waiting for inherited pipes after the direct child exits or is killed.
	cmd.WaitDelay = time.Second
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	stdout, stderr := strings.ReplaceAll(out.String(), token, "[redacted]"), strings.ReplaceAll(errb.String(), token, "[redacted]")
	if ctx.Err() != nil {
		return -1, "", "", ctx.Err()
	}
	if err == nil {
		return 0, stdout, stderr, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		// A real exit code is the contract, not an error: the caller classifies it.
		return exitErr.ExitCode(), stdout, stderr, nil
	}
	// Start, I/O, and WaitDelay errors do not establish whether payment occurred.
	return -1, stdout, stderr, err
}

// ClassifyOutput turns one invocation's exit code and output into a Result.
//
// The classification of the exit code is the tool's documented contract. The
// parsing is deliberately forgiving about extra lines and strict about the
// fields that matter: an unparseable success is not a success.
func ClassifyOutput(exitCode int, stdout, stderr string) (Result, error) {
	outcome := Classify(exitCode)
	res := Result{Outcome: outcome, Said: strings.TrimSpace(lastLine(stderr))}
	if outcome != OutcomeDone {
		if res.Said == "" {
			res.Said = strings.TrimSpace(lastLine(stdout))
		}
		return res, nil
	}
	bought, err := parseBought(stdout)
	if err != nil {
		// Exit 0 with output we cannot read is not evidence of a purchase.
		return Result{Outcome: OutcomeUnknown, Said: "exit 0 with unreadable output: " + err.Error()}, err
	}
	res.Bought = bought
	res.AlreadyBought = bought.Again
	return res, nil
}

// parseBought reads the LAST JSON object in stdout that carries paid_sat/again,
// because the tool may print the exit's own answers line by line and only the
// purchase answer is ours.
func parseBought(stdout string) (*Bought, error) {
	var found *Bought
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var candidate Bought
		if err := json.Unmarshal([]byte(line), &candidate); err != nil {
			continue
		}
		if candidate.Package.ID == "" && !candidate.Again && candidate.PaidSat == 0 {
			continue
		}
		found = &candidate
	}
	if found == nil {
		return nil, fmt.Errorf("%w: no purchase answer found", ErrUnexpectedOutput)
	}
	// A package id is `p` and 16 small hex digits; anything else did not come
	// from the exit in the shape the tool documents.
	if found.Package.ID != "" && !isPackageID(found.Package.ID) {
		return nil, fmt.Errorf("%w: package id %q is not one the tool writes", ErrUnexpectedOutput, found.Package.ID)
	}
	if found.Key != "" && !isKeyHex(found.Key) {
		return nil, fmt.Errorf("%w: key is not 64 hex digits", ErrUnexpectedOutput)
	}
	return found, nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}

// isPackageID mirrors the tool's own check: `p` and 16 small hex digits.
func isPackageID(id string) bool {
	if len(id) != 17 || id[0] != 'p' {
		return false
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// isKeyHex mirrors the tool's own check: 64 hex digits.
func isKeyHex(k string) bool {
	if len(k) != 64 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
