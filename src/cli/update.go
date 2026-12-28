package cli

import (
	"fmt"
	"strings"
)

// UpdateStatusProvider is the seam the daemon uses to hand the live update
// checker to the CLI server, modelled on PeeringStatusProvider. It is
// optional: a CLI-only build answers with the status it was constructed with.
//
// The interface speaks in UpdateStatus (a plain struct declared in types.go)
// rather than in the updatecheck package's own type, because this module is a
// separate Go module that the root module already depends on — importing the
// root module back would close a module cycle. The adapter that maps
// updatecheck.Status onto UpdateStatus lives on the daemon side.
type UpdateStatusProvider interface {
	// UpdateStatus returns the cached answer without touching the network.
	UpdateStatus() UpdateStatus
	// CheckForUpdate performs a live check and returns the fresh answer.
	CheckForUpdate() UpdateStatus
}

// SetUpdateStatusProvider wires the live update view used by the admin board.
func (s *CLIServer) SetUpdateStatusProvider(p UpdateStatusProvider) {
	s.updateProvider = p
}

// cachedUpdateStatus returns the update block for the `version` command.
// A nil provider is reported as "not run yet" rather than as up to date.
func (s *CLIServer) cachedUpdateStatus(force bool) (UpdateStatus, bool) {
	if s.updateProvider == nil {
		return UpdateStatus{}, false
	}
	if force {
		return s.updateProvider.CheckForUpdate(), true
	}
	return s.updateProvider.UpdateStatus(), true
}

// updateSummary renders one human-readable line for `tollgate version`.
//
// The rendering rules are the point of this function, so they live in one
// place rather than in an ad-hoc caller:
//
//   - a failed check says UNKNOWN, never "up to date";
//   - an unorderable pair says UNKNOWN, never "up to date";
//   - a never-checked checker says so, and names the command that checks.
func updateSummary(u UpdateStatus, providerPresent bool) string {
	if !providerPresent {
		return "update check: unavailable in this build (the daemon publishes no update status)"
	}
	channel := u.Channel
	if channel == "" {
		channel = "stable"
	}
	if u.Error != "" {
		return fmt.Sprintf("update check: UNKNOWN — %s (channel %s; run `tollgate version --check`)", u.Error, channel)
	}
	if u.Latest == "" && u.CheckedAt == "" {
		return fmt.Sprintf("update check: not run yet (channel %s; run `tollgate version --check`)", channel)
	}
	if !u.Comparable {
		reason := "the installed or published version is not a release marker"
		if strings.TrimSpace(u.Current) == "" {
			reason = "the installed version is not recorded"
		}
		return fmt.Sprintf("update check: UNKNOWN — %s (installed %s, channel %s, checked %s)",
			reason, displayOrUnknown(u.Current), channel, displayOrUnknown(u.CheckedAt))
	}
	if u.UpdateAvailable {
		return fmt.Sprintf("update available: %s → %s (channel %s, checked %s)",
			displayOrUnknown(u.Current), u.Latest, channel, displayOrUnknown(u.CheckedAt))
	}
	return fmt.Sprintf("up to date: %s is the newest on channel %s (checked %s)",
		displayOrUnknown(u.Current), channel, displayOrUnknown(u.CheckedAt))
}

func displayOrUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown"
	}
	return s
}
