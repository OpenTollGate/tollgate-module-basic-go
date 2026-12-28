package fips_exit

import (
	"errors"
	"fmt"
	"time"
)

// ErrEndWouldShorten is returned by SetEnd when the requested end is not later
// than the account's current one.
//
// It exists because of a measured fact that contradicts the intuition: on
// fips-exitd v0.3.0, `until` is a SETTER, not a "later only" extender. It accepts
// a value LOWER than the current end and the account's deadline moves backwards.
// Verified twice on gl-mt3000:
//
//	until t2 2000000000  -> ok
//	usage t2             -> account t2 1000000 0 0 2000000000
//	until t2 1800000000  -> ok          (LOWER, accepted)
//	usage t2             -> account t2 1000000 0 0 1800000000
//
// Nothing on the exit refuses that, so a gate whose clock or arithmetic is wrong
// can silently cut a paying customer short. The guard therefore lives on this
// side: SetEnd will not issue a shortening command, and the caller gets a
// distinguishable error rather than a silent one.
var ErrEndWouldShorten = errors.New("fips_exit: refusing to shorten an account's end")

// IsEndWouldShorten reports whether err is the shortening refusal, so a caller
// can tell "I refused to cut this customer short" from "the socket was down".
func IsEndWouldShorten(err error) bool { return errors.Is(err, ErrEndWouldShorten) }

// SetEnd moves an account's deadline forward, refusing anything that is not
// strictly later than what the account currently has.
//
// cur is the Account the caller last read with GetAccount; it is required because
// the daemon will not tell us what the previous end was after we have changed it.
// A fresh account has HasUntil false and a zero Until, so any end is an extension
// there — a guard that treated zero as a real deadline would refuse every first
// grant.
//
// An equal end is refused as well: it is not an extension, and a caller that meant
// to grant more but computed no change should hear about it instead of seeing a
// silent no-op that looks like success.
func (c ControlSocket) SetEnd(name string, cur Account, want time.Time) error {
	if !want.After(cur.Until) || (cur.HasUntil && want.Equal(cur.Until)) {
		return fmt.Errorf("%w: account %q has end %s, refusing to set %s",
			ErrEndWouldShorten, name, describeEnd(cur), want.UTC().Format(time.RFC3339))
	}
	_, _, err := c.Do(fmt.Sprintf("until %s %d", name, want.Unix()))
	return err
}

// describeEnd renders an account's current end for an error message, naming the
// no-end case explicitly so "0" is never mistaken for the epoch.
func describeEnd(a Account) string {
	if !a.HasUntil {
		return "(none)"
	}
	return a.Until.UTC().Format(time.RFC3339)
}
