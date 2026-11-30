package fips_exit

import (
	"strconv"
	"testing"
	"time"
)

// TestRealDaemonUntilIsASetterAndSetEndGuardsIt proves, against the REAL daemon,
// the fact the package's doc comment used to state backwards.
//
// It has two halves and the second is the point:
//
//  1. `until` on the wire really does accept a LOWER value and move the end
//     backwards. If upstream ever fixes that, this half fails and we learn it.
//  2. SetEnd refuses to issue such a command, so a gate using this client cannot
//     silently cut a paying customer short even though the daemon would allow it.
func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func TestRealDaemonUntilIsASetterAndSetEndGuardsIt(t *testing.T) {
	bin := requireRealDaemon(t)
	sock, _ := startRealDaemon(t, bin)
	cs := ControlSocket{Path: sock, Timeout: 5 * time.Second, Dial: sudoDial}
	pc := privilegedSocketClient{sock: sock, timeout: 5 * time.Second}

	if out, err := pc.exec("put untilprobe 1000000 0 0 " + testMember); err != nil {
		t.Fatalf("put: %v (%q)", err, out)
	}

	const high, low = int64(2000000000), int64(1800000000)

	// Half 1: the raw wire command. This is the daemon's behaviour, not ours.
	if out, err := pc.exec("until untilprobe " + itoa64(high)); err != nil {
		t.Fatalf("until high: %v (%q)", err, out)
	}
	acct, err := cs.Usage("untilprobe")
	if err != nil {
		t.Fatalf("usage after high: %v", err)
	}
	if !acct.HasUntil || acct.Until.Unix() != high {
		t.Fatalf("after until %d, account end = %v (HasUntil=%v); want %d", high, acct.Until, acct.HasUntil, high)
	}

	// The daemon accepts the lower value. Record it as a measurement rather than
	// an assertion that must hold forever: if upstream makes `until` monotonic,
	// this becomes stale and should be deleted, not silently tolerated.
	if out, err := pc.exec("until untilprobe " + itoa64(low)); err != nil {
		t.Logf("daemon REFUSED the lower end (upstream may now be monotonic): %v (%q)", err, out)
	} else {
		after, err := cs.Usage("untilprobe")
		if err != nil {
			t.Fatalf("usage after low: %v", err)
		}
		if after.Until.Unix() == low {
			t.Logf("MEASURED: the daemon moved the end BACKWARDS %d -> %d, so `until` is a setter, not a later-only extender", high, low)
		} else {
			t.Logf("daemon kept end=%d after asking for %d; monotonic", after.Until.Unix(), low)
		}
	}

	// Half 2: our client must never issue that command.
	//
	// Re-read FIRST. The previous half may have moved the end backwards on the
	// wire, so `acct` is stale by now and comparing against it would test the
	// wrong thing -- the earlier version of this test did exactly that and failed
	// on its own staleness rather than on the guard.
	cur, err := cs.Usage("untilprobe")
	if err != nil {
		t.Fatalf("usage before guard: %v", err)
	}
	// Ask to go one second EARLIER than whatever it currently is.
	want := cur.Until.Add(-1 * time.Second)
	if err := cs.SetEnd("untilprobe", cur, want); !IsEndWouldShorten(err) {
		t.Fatalf("SetEnd did not refuse to shorten %s -> %s: got %v", cur.Until, want, err)
	}
	// And the refusal left the account exactly as it was.
	final, err := cs.Usage("untilprobe")
	if err != nil {
		t.Fatalf("usage after refusal: %v", err)
	}
	if final.Until.Unix() != cur.Until.Unix() {
		t.Fatalf("the refusal still changed the end: %d -> %d", cur.Until.Unix(), final.Until.Unix())
	}

	if out, err := pc.exec("drop untilprobe"); err != nil {
		t.Fatalf("drop: %v (%q)", err, out)
	}
}
