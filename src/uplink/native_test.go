package uplink

import (
	"errors"
	"testing"
	"time"
)

// This document is copied from the shape fips-exit-client actually writes
// (client/src/daemon.rs, status_text). A test that invents its own format
// would prove nothing about the real client.
const realStatusDocument = `pid=4021
exit=fd69:e31a:afd5:9498:d6e:7396:6e28:8e10
exit_npub=npub1abc
inner_ipv4=100.64.12.34
inner_ipv6=fd69:e31a:afd5:9498:d6e:7396:6e28:8e10
to_exit_packets=91
to_exit_bytes=184320
from_exit_packets=77
from_exit_bytes=90112
last_from_exit=1795809600
last_to_exit=1795809605
not_from_exit=0
from_exit_malformed=0
from_exit_not_to_us=0
from_exit_blocked_source=0
from_exit_blocked_icmp_error=0
tun_write_failed=0
tun_malformed=0
tun_not_ours=0
tun_link_local=0
tun_fips_port=0
send_failed=0
relay_queries=3
relay_answers=3
relay_dropped=0
mode=network
fips_marked=yes
updated=1795809610
`

func TestParseRealNativeStatus(t *testing.T) {
	now := time.Unix(1795809610, 0).UTC()
	s, err := ParseNativeStatus([]byte(realStatusDocument), now)
	if err != nil {
		t.Fatal(err)
	}
	if s.PID != 4021 {
		t.Fatalf("pid = %d", s.PID)
	}
	if s.ExitNpub != "npub1abc" {
		t.Fatalf("exit = %q", s.ExitNpub)
	}
	if s.Mode != "network" {
		t.Fatalf("mode = %q", s.Mode)
	}
	if s.ToExitBytes != 184320 || s.FromExitBytes != 90112 {
		t.Fatalf("counters = %d/%d", s.ToExitBytes, s.FromExitBytes)
	}
	if !s.LastFromExit.Equal(time.Unix(1795809600, 0).UTC()) {
		t.Fatalf("last_from_exit = %v", s.LastFromExit)
	}
	if !s.Updated.Equal(now) {
		t.Fatalf("updated = %v", s.Updated)
	}
}

// Everything a native client reports is reported, never measured, so it can
// explain but can never allow a sale.
func TestNativeEvidenceIsNeverMeasured(t *testing.T) {
	now := time.Unix(1795809610, 0).UTC()
	s, err := ParseNativeStatus([]byte(realStatusDocument), now)
	if err != nil {
		t.Fatal(err)
	}
	ev := s.Evidence(now, time.Minute)
	if len(ev) == 0 {
		t.Fatal("no evidence produced from a full status document")
	}
	for _, e := range ev {
		if e.Measured {
			t.Fatalf("native report marked as measured: %+v", e)
		}
		if e.Source != "fips-exit-client" {
			t.Fatalf("wrong source: %+v", e)
		}
	}
	// And a snapshot made only of native evidence must deny.
	snap := Snapshot{SchemaVersion: 1, Evidence: ev}
	if v := Decide(snap, Required{"https-payload"}, now); v.Allowed {
		t.Fatal("native-only snapshot authorised a sale")
	}
}

// A client that has said nothing about a counter must not read as zero.
func TestNativeAbsentKeysAreNotZero(t *testing.T) {
	s, err := ParseNativeStatus([]byte("pid=7\nmode=network\n"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.Present["to_exit_bytes"] {
		t.Fatal("absent counter reported as present")
	}
	for _, e := range s.Evidence(time.Now(), time.Minute) {
		if e.Name == "client-to-exit" {
			t.Fatalf("absent counter produced evidence: %+v", e)
		}
	}
}

// Garbage values are dropped, not defaulted.
func TestNativeMalformedValuesAreDropped(t *testing.T) {
	doc := "pid=notanumber\nto_exit_bytes=-5\nupdated=yesterday\nmode=network\n"
	s, err := ParseNativeStatus([]byte(doc), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"pid", "to_exit_bytes", "updated"} {
		if s.Present[k] {
			t.Fatalf("%s accepted a malformed value", k)
		}
	}
	if !s.Present["mode"] {
		t.Fatal("valid key dropped alongside invalid ones")
	}
}

func TestNativeEmptyIsNoStatus(t *testing.T) {
	for _, doc := range []string{"", "   \n\n", "# only a comment\n"} {
		if _, err := ParseNativeStatus([]byte(doc), time.Now()); !errors.Is(err, ErrNoNativeStatus) {
			t.Fatalf("%q reported %v", doc, err)
		}
	}
}

// A restart changes the PID; the adapter must surface it so a caller can tell
// a new process from a stale one.
func TestNativeRestartIsVisible(t *testing.T) {
	a, _ := ParseNativeStatus([]byte("pid=100\nupdated=1795809610\nmode=network\n"), time.Now())
	b, _ := ParseNativeStatus([]byte("pid=101\nupdated=1795809610\nmode=network\n"), time.Now())
	if a.PID == b.PID {
		t.Fatal("restart not visible in parsed status")
	}
}
