package merchant

import "testing"

// The merchant half of the mining credit: once the mining route (src/mining) has
// decided a share is worth `allotment` milliseconds, the access it grants is
// created or extended by AddAllotment — nothing else. These tests pin that the
// real Merchant, not a fake, honours the two rules the ESP32 firmware's share
// handler relies on:
//
//  1. a credit for a client with NO session creates one (the firmware's
//     session_create path), so a miner's very first accepted share buys access;
//  2. a credit for a client with a live session EXTENDS it without moving the
//     anchor (session_extend), so N shares are N shares of time, not one.
func TestMiningCreditCreatesThenExtendsASession(t *testing.T) {
	const macAddress = "8c:16:45:0d:6f:c5"
	m := &Merchant{}

	// 1. First accepted share: no session existed a moment ago.
	if state, err := m.GetSessionState(macAddress); err != nil || state != SessionStateNone {
		t.Fatalf("precondition: state=%q err=%v, want none", state, err)
	}

	first, err := m.AddAllotment(macAddress, "milliseconds", 41000)
	if err != nil {
		t.Fatalf("AddAllotment (first mining credit): %v", err)
	}
	if first == nil || first.Allotment != 41000 {
		t.Fatalf("first credit produced %+v, want a 41000 ms session", first)
	}
	if first.Metric != "milliseconds" {
		t.Fatalf("mining credit created a %q session; a mining credit is always milliseconds", first.Metric)
	}
	if state, err := m.GetSessionState(macAddress); err != nil || state != SessionStateActive {
		t.Fatalf("after the first credit: state=%q err=%v, want active", state, err)
	}

	// 2. Second share: the SAME session grows, and its anchor is untouched, so
	//    the time already paid for is not restarted.
	anchor := first.StartTime
	second, err := m.AddAllotment(macAddress, "milliseconds", 1234)
	if err != nil {
		t.Fatalf("AddAllotment (second mining credit): %v", err)
	}
	if second.Allotment != 41000+1234 {
		t.Fatalf("second credit made the allotment %d, want 42234 (extend, not replace)", second.Allotment)
	}
	if second.StartTime != anchor {
		t.Fatalf("the second credit moved the session anchor %d -> %d; a top-up must not restart the meter",
			anchor, second.StartTime)
	}
}

// TestMiningCreditDoesNotCreditAZeroShare pins the boundary the mining route also
// guards: a credit of zero must never create a session, because a session with a
// zero watermark is a client the gate will close on the next sweep while telling
// the miner its share was accepted.
func TestMiningCreditDoesNotCreditAZeroShare(t *testing.T) {
	const macAddress = "8c:16:45:0d:6f:c5"
	m := &Merchant{}

	session, err := m.AddAllotment(macAddress, "milliseconds", 0)
	if err != nil {
		t.Fatalf("AddAllotment(0): %v", err)
	}
	if session == nil {
		return
	}
	// If a session was created, it must at least be immediately expired rather
	// than reporting active: a zero allotment is not access.
	if state, _ := m.GetSessionState(macAddress); state == SessionStateActive {
		t.Fatalf("a zero-millisecond mining credit reported an ACTIVE session (allotment %d)", session.Allotment)
	}
}
