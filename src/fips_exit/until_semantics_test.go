package fips_exit

import (
	"testing"
	"time"
)

// These pin the ONE thing about `until` that was measured on hardware and that
// the package's own doc comment used to state backwards.
//
// Measured on fips-exitd v0.3.0 (aarch64 musl) on gl-mt3000, twice:
//
//	until t2 2000000000  -> ok
//	usage t2             -> account t2 1000000 0 0 2000000000
//	until t2 1800000000  -> ok          (LOWER, accepted)
//	usage t2             -> account t2 1000000 0 0 1800000000
//
// So `until` is a SETTER, not a "later only" extender, and the end can move
// BACKWARDS. That matters because a gate that treats the value it reads back as
// authoritative truth will silently shorten a paying customer's access if its own
// clock or arithmetic is wrong — nothing on the exit refuses it.
//
// The client cannot prevent the daemon honouring it, so the guard lives here:
// SetEnd refuses to send a value LOWER than what the account currently has, and
// says why, rather than quietly issuing a shortening command.

func at(sec int64) time.Time { return time.Unix(sec, 0) }

// accountWithEnd is the shape GetAccount returns after a `usage` read.
func accountWithEnd(sec int64) Account {
	return Account{Granted: 1000000, Until: at(sec), HasUntil: true}
}

func TestSetEndRefusesToShortenAnAccount(t *testing.T) {
	cs := ControlSocket{Path: "/nonexistent", Timeout: time.Second}
	cur := accountWithEnd(2000000000)

	err := cs.SetEnd("t2", cur, at(1800000000))
	if err == nil {
		t.Fatal("SetEnd accepted a LOWER end: the daemon honours it, so this would shorten a paying customer's access")
	}
	if !IsEndWouldShorten(err) {
		t.Fatalf("the refusal must be identifiable as a shorten-attempt, got: %v", err)
	}
}

func TestSetEndAllowsExtending(t *testing.T) {
	cs := ControlSocket{Path: "/nonexistent", Timeout: time.Second}
	cur := accountWithEnd(1800000000)
	// A dial to a nonexistent socket fails; we only need it to get PAST the
	// shorten guard, which is the behaviour under test.
	err := cs.SetEnd("t2", cur, at(2000000000))
	if IsEndWouldShorten(err) {
		t.Fatalf("extending was refused as a shortening attempt: %v", err)
	}
}

func TestSetEndAllowsTheFirstEndOnAFreshAccount(t *testing.T) {
	// Until is zero and HasUntil false on a fresh account, so ANY end is an
	// extension, not a shortening. A guard that treated 0 as a real deadline
	// would refuse every first grant.
	cs := ControlSocket{Path: "/nonexistent", Timeout: time.Second}
	fresh := Account{Granted: 1000000} // Until zero, HasUntil false
	err := cs.SetEnd("t2", fresh, at(1800000000))
	if IsEndWouldShorten(err) {
		t.Fatalf("a first end on a fresh account was refused as shortening: %v", err)
	}
}

func TestSetEndRefusesEqualEnd(t *testing.T) {
	// Equal is not "later", so it is not an extension. Sending it is harmless on
	// the wire but it masks a caller whose arithmetic produced no change when it
	// meant to grant more — so it is refused as a no-op, distinctly from shortening.
	cs := ControlSocket{Path: "/nonexistent", Timeout: time.Second}
	cur := accountWithEnd(1800000000)
	err := cs.SetEnd("t2", cur, at(1800000000))
	if err == nil {
		t.Fatal("SetEnd accepted an equal end: a caller that meant to extend got no error and no extension")
	}
}
