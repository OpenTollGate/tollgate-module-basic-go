// Package reputation keeps the local, per-upstream history that decides
// whether an upstream "worked for you" or is to be avoided.
//
// It mirrors phase 1 of fips-exit's reputation design (docs/reputation.md):
// states, not a score; no probing; the client's own experience only. Published
// reports and certificates are read by a separate layer and only warn — they
// never turn into "avoid".
package reputation

import "time"

// State is the three-valued verdict shown for an upstream.
type State string

const (
	// StateWorked means at least one recent session reached the upstream and
	// no rule says to avoid it.
	StateWorked State = "worked"
	// StateAvoid means the upstream repeatedly did not reach, or took payment
	// for packages it did not serve.
	StateAvoid State = "avoid"
	// StateNothing means there is not enough recent history to say either way.
	StateNothing State = "nothing"
)

// Session is one continuous use of an upstream, from first contact to
// disconnect or loss. Times are UTC.
type Session struct {
	Start          time.Time `json:"start"`
	End            time.Time `json:"end,omitempty"`
	Reached        bool      `json:"reached"`
	ConnectMS      uint64    `json:"connect_ms,omitempty"`
	LatencyMS      uint64    `json:"latency_ms,omitempty"`
	MbitS          float64   `json:"mbit_s,omitempty"`
	Drops          uint64    `json:"drops,omitempty"`
	Seconds        uint64    `json:"seconds,omitempty"`
	Usage          uint64    `json:"usage,omitempty"`
	BytesTo        uint64    `json:"bytes_to,omitempty"`
	BytesFrom      uint64    `json:"bytes_from,omitempty"`
	PaidSats       uint64    `json:"paid_sats,omitempty"`
	UnservedSecond uint64    `json:"unserved_seconds,omitempty"`
	Reason         string    `json:"reason,omitempty"`
}

// Package is one purchase from an upstream. The judge weighs packages by what
// was paid, and only packages that are over are judged.
type Package struct {
	ID              string    `json:"id"`
	At              time.Time `json:"at"`
	PaidSats        uint64    `json:"paid_sats"`
	Allotment       uint64    `json:"allotment,omitempty"`
	Served          bool      `json:"served"`
	Over            bool      `json:"over"`
	UnservedSeconds uint64    `json:"unserved_seconds,omitempty"`
}

// Upstream is the stored history of one upstream, keyed by its advertisement
// pubkey (hex). GatewayIP is the last address it was reached at.
type Upstream struct {
	Pubkey     string    `json:"pubkey"`
	GatewayIP  string    `json:"gateway_ip,omitempty"`
	KnownSince time.Time `json:"known_since"`
	LastSeen   time.Time `json:"last_seen"`
	Sessions   []Session `json:"sessions,omitempty"`
	Packages   []Package `json:"packages,omitempty"`
}

// currentSession returns the newest session if it is still open.
func (u *Upstream) currentSession() *Session {
	if len(u.Sessions) == 0 {
		return nil
	}
	s := &u.Sessions[len(u.Sessions)-1]
	if s.End.IsZero() {
		return s
	}
	return nil
}

// openPackage returns the newest package if it is not over yet.
func (u *Upstream) openPackage() *Package {
	for i := len(u.Packages) - 1; i >= 0; i-- {
		if !u.Packages[i].Over {
			return &u.Packages[i]
		}
	}
	return nil
}
