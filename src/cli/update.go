package cli

// UpdateRelease is the newest release the configured channel carries.
type UpdateRelease struct {
	Version   string `json:"version"`
	Link      string `json:"link,omitempty"`
	Published string `json:"published,omitempty"`
}

// UpdateStatus is the cached answer to "is the release channel carrying
// something newer than this router runs?".
//
// State is ALWAYS present. The states are:
//
//	starting            no check has completed yet
//	ok                  a newer release exists (UpdateAvailable), or the
//	                    installed build is ahead of the channel
//	up_to_date          installed == channel head
//	no_release          the channel currently publishes nothing
//	offline             the source was unreachable
//	unsupported_target  package updates do not apply to this image
//	conflict            the feed disagrees with itself
//	unknown             the answer could not be established
//
// `unknown` must render as "check now", never as "up to date": a checker that
// silently reports up_to_date when it could not look is worse than no checker.
// This shape is the contract the admin board consumes (A-PR2); `latest` is
// null with a Reason whenever a release could not be established.
type UpdateStatus struct {
	Installed       string         `json:"installed"`
	Channel         string         `json:"channel"`
	CheckedAt       string         `json:"checked_at,omitempty"`
	Source          string         `json:"source"`
	Latest          *UpdateRelease `json:"latest"`
	UpdateAvailable bool           `json:"update_available"`
	State           string         `json:"state"`
	Reason          string         `json:"reason,omitempty"`
}

// UpdateStatusProvider is implemented beside the daemon's update checker. It
// is optional: a CLI-only build answers `unknown` rather than pretending the
// question was answered.
type UpdateStatusProvider interface {
	UpdateStatus(force bool) UpdateStatus
}

// UnknownUpdateStatus is the honest answer when no checker is wired.
func UnknownUpdateStatus(installed, reason string) UpdateStatus {
	return UpdateStatus{
		Installed: installed,
		Channel:   "stable",
		State:     "unknown",
		Reason:    reason,
	}
}

// FormatUpdateStatus renders one update status as the operator-facing lines
// appended to `tollgate version`. It never collapses `unknown` into
// "up to date".
func FormatUpdateStatus(s UpdateStatus) string {
	switch s.State {
	case "up_to_date":
		if s.Latest != nil {
			return "update: up to date (" + s.Installed + ", channel " + s.Channel + ")"
		}
		return "update: up to date (channel " + s.Channel + ")"
	case "ok":
		if s.UpdateAvailable && s.Latest != nil {
			out := "update: " + s.Installed + " installed, " + s.Latest.Version + " available (channel " + s.Channel + ")"
			if s.Latest.Link != "" {
				out += "\n" + s.Latest.Link
			}
			return out
		}
		if s.Reason != "" {
			return "update: " + s.Reason
		}
		return "update: no update offered (channel " + s.Channel + ")"
	case "starting":
		return "update: not checked yet — run `tollgate version --check`"
	}
	out := "update: " + s.State
	if s.Reason != "" {
		out += " — " + s.Reason
	}
	return out + " (run `tollgate version --check` to retry)"
}
