package mining

import (
	"testing"
	"time"
)

// The gateway-wide counter exists so an interop test can answer one question that
// per-client state cannot: was an identical share credited twice? A single
// client's hashrate looks the same whether it mined twice or was paid twice, so
// a running total is the only honest observable.

func TestTotalsCountEveryShareOnce(t *testing.T) {
	m := NewMemoryStats()
	m.SetClock(func() time.Time { return time.Unix(1700000000, 0) })

	m.Update("10.0.0.1", 1, true)
	m.Update("10.0.0.1", 1, false)
	m.Update("10.0.0.2", 1, true)

	got := m.Totals()
	if got.TotalShares != 3 {
		t.Errorf("TotalShares = %d, want 3", got.TotalShares)
	}
	if got.TotalAccepted != 2 {
		t.Errorf("TotalAccepted = %d, want 2", got.TotalAccepted)
	}
	if got.TotalRejected != 1 {
		t.Errorf("TotalRejected = %d, want 1", got.TotalRejected)
	}
	if got.ActiveMiners != 2 {
		t.Errorf("ActiveMiners = %d, want 2", got.ActiveMiners)
	}
}

// A rejected share still counts as a share. If TotalAccepted moved for a
// rejection, every replay would look like new work and the check would be useless.
func TestRejectedShareDoesNotMoveAccepted(t *testing.T) {
	m := NewMemoryStats()
	m.SetClock(func() time.Time { return time.Unix(1700000000, 0) })

	m.Update("10.0.0.1", 1, true)
	before := m.Totals().TotalAccepted

	m.Update("10.0.0.1", 1, false)

	after := m.Totals().TotalAccepted
	if after != before {
		t.Errorf("TotalAccepted moved on a rejected share: %d -> %d", before, after)
	}
	if m.Totals().TotalRejected != 1 {
		t.Errorf("TotalRejected = %d, want 1", m.Totals().TotalRejected)
	}
}

// The totals start at zero and ActiveMiners is 0 before anyone mines, so a caller
// cannot mistake "no shares yet" for "one miner with nothing to do".
func TestTotalsStartEmpty(t *testing.T) {
	m := NewMemoryStats()
	got := m.Totals()
	if got.TotalShares != 0 || got.TotalAccepted != 0 || got.TotalRejected != 0 {
		t.Errorf("fresh ledger is not zeroed: %+v", got)
	}
	if got.ActiveMiners != 0 {
		t.Errorf("ActiveMiners = %d on a fresh ledger, want 0", got.ActiveMiners)
	}
}

// Lookup must not record anything: reading the ledger is not mining, and a read
// path that incremented totals would make the replay check lie in the safe
// direction (it would always see movement).
func TestLookupDoesNotCount(t *testing.T) {
	m := NewMemoryStats()
	m.SetClock(func() time.Time { return time.Unix(1700000000, 0) })
	m.Update("10.0.0.1", 1, true)

	before := m.Totals()
	_ = m.Lookup("10.0.0.1")
	after := m.Totals()

	if after != before {
		t.Errorf("Lookup changed the totals: %+v -> %+v", before, after)
	}
}

// Concurrent shares must not lose an increment: the counter is the observable a
// test trusts, so a race that drops one makes a real double-credit invisible.
func TestTotalsUnderConcurrency(t *testing.T) {
	m := NewMemoryStats()
	m.SetClock(func() time.Time { return time.Unix(1700000000, 0) })

	const workers, each = 8, 50
	done := make(chan struct{})
	for i := 0; i < workers; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < each; j++ {
				m.Update("10.0.0.1", 1, true)
			}
		}()
	}
	for i := 0; i < workers; i++ {
		<-done
	}

	want := uint64(workers * each)
	if got := m.Totals().TotalAccepted; got != want {
		t.Errorf("TotalAccepted = %d under concurrency, want %d (lost increments)", got, want)
	}
}

// An unattributed share cannot credit anyone, but it must still move the gateway
// total. Otherwise a replayed share is invisible on a target where client
// identification fails (a non-OpenWrt host has no ARP table), and the replay
// check would pass by having nothing to observe.
func TestUnattributedShareStillCounts(t *testing.T) {
	m := NewMemoryStats()
	m.SetClock(func() time.Time { return time.Unix(1700000000, 0) })

	m.NoteUnattributed(false)
	m.NoteUnattributed(true)

	got := m.Totals()
	if got.TotalShares != 2 {
		t.Errorf("TotalShares = %d after 2 unattributed shares, want 2", got.TotalShares)
	}
	if got.TotalRejected != 1 || got.TotalAccepted != 1 {
		t.Errorf("accepted/rejected = %d/%d, want 1/1", got.TotalAccepted, got.TotalRejected)
	}
	// No client was named, so no miner is active: a share nobody could be
	// credited for must not look like a live miner.
	if got.ActiveMiners != 0 {
		t.Errorf("ActiveMiners = %d, want 0 (no client was identified)", got.ActiveMiners)
	}
}
