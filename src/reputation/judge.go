package reputation

import "time"

const (
	// judgeWindow is the span the states look at: the last 90 days.
	judgeWindow = 90 * 24 * time.Hour
	// avoidSessions is how many newest sessions must have failed to reach.
	avoidSessions = 3
	// avoidDays is the minimum number of distinct UTC days those failures
	// must span. A single outage afternoon is not a pattern.
	avoidDays = 2
)

// Judge returns the state for one upstream at now, using only its own history.
//
// Order matters:
//
//  1. Avoid by reach: the newest three sessions did not reach the upstream,
//     and they were on at least two UTC days.
//  2. Avoid by packages: of the packages that are over in the window, the ones
//     not served weigh more (in sats) than the ones served.
//  3. Worked: some session reached it.
//  4. Nothing: neither.
//
// Reports are not an input. The published reputation layer may show them
// beside this state, but it must never make an upstream avoid on its own.
func Judge(u *Upstream, now time.Time) State {
	if u == nil {
		return StateNothing
	}
	cutoff := now.Add(-judgeWindow)

	recent := make([]Session, 0, len(u.Sessions))
	for _, s := range u.Sessions {
		if s.Start.Before(cutoff) {
			continue
		}
		recent = append(recent, s)
	}

	if avoidByReach(recent) {
		return StateAvoid
	}
	if avoidByPackages(u.Packages, cutoff) {
		return StateAvoid
	}
	for _, s := range recent {
		if s.Reached {
			return StateWorked
		}
	}
	return StateNothing
}

func avoidByReach(recent []Session) bool {
	if len(recent) < avoidSessions {
		return false
	}
	newest := recent[len(recent)-avoidSessions:]
	days := map[string]struct{}{}
	for _, s := range newest {
		if s.Reached {
			return false
		}
		days[s.Start.UTC().Format("2006-01-02")] = struct{}{}
	}
	return len(days) >= avoidDays
}

func avoidByPackages(packages []Package, cutoff time.Time) bool {
	var served, unserved uint64
	for _, p := range packages {
		if !p.Over || p.At.Before(cutoff) {
			continue
		}
		if p.Served {
			served += p.PaidSats
			continue
		}
		unserved += p.PaidSats
	}
	return unserved > served
}
