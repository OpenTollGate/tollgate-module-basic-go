package main

import (
	"context"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/cli"
	"github.com/OpenTollGate/tollgate-module-basic-go/updatecheck"
)

// updateCheckTimeout bounds the on-demand `version --check` fetch so a hung
// feed cannot wedge the CLI socket handler. The background loop uses its own
// per-fetch timeout inside the checker.
const updateCheckTimeout = 20 * time.Second

// cliUpdateTimeFormat is how the check timestamp crosses the CLI seam. RFC3339
// in UTC keeps the JSON stable and timezone-free for the board.
const cliUpdateTimeFormat = time.RFC3339

// updateStatusAdapter bridges the live updatecheck.Checker onto the CLI
// module's UpdateStatusProvider seam.
//
// The CLI module is a separate Go module that the root module already depends
// on, so it cannot import updatecheck back without closing a module cycle.
// The seam therefore speaks cli.UpdateStatus (a flat struct of strings), and
// this adapter — which lives on the daemon side, where both packages are
// visible — is the only place the two types meet.
type updateStatusAdapter struct {
	checker *updatecheck.Checker
}

// UpdateStatus reports the cached answer without touching the network. This is
// the path the admin board and `tollgate version` take, so it must never block
// on a fetch.
func (a updateStatusAdapter) UpdateStatus() cli.UpdateStatus {
	if a.checker == nil {
		return cli.UpdateStatus{}
	}
	return statusToCLI(a.checker.Last())
}

// CheckForUpdate performs a live check. It is only reached through the explicit
// `version --check` path; it uses a bounded timeout so a hung feed cannot wedge
// the CLI socket handler.
func (a updateStatusAdapter) CheckForUpdate() cli.UpdateStatus {
	if a.checker == nil {
		return cli.UpdateStatus{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
	defer cancel()
	return statusToCLI(a.checker.CheckNow(ctx))
}

// statusToCLI is the single mapping between the two representations, so a
// field added on one side cannot silently go unpopulated on the other.
func statusToCLI(s updatecheck.Status) cli.UpdateStatus {
	out := cli.UpdateStatus{
		Current:         s.Current,
		Latest:          s.Latest,
		UpdateAvailable: s.UpdateAvailable,
		Comparable:      s.Comparable,
		Channel:         s.Channel,
		Error:           s.Err,
	}
	if !s.CheckedAt.IsZero() {
		out.CheckedAt = s.CheckedAt.UTC().Format(cliUpdateTimeFormat)
	}
	return out
}
