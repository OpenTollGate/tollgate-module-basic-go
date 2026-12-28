package fips_carrier

import "testing"

func TestSequenceWindowBounds(t *testing.T) {
	for _, size := range []int{0, -1, MaxSequenceWindow + 1} {
		if _, err := NewSequenceWindow(size); err == nil {
			t.Fatalf("size %d accepted", size)
		}
	}
	var nilWindow *SequenceWindow
	if got := nilWindow.Observe(1); got.Accepted || !got.Stale {
		t.Fatalf("nil window must fail closed: %#v", got)
	}
}

func TestSequenceWindowReportsLossReorderAndDuplicate(t *testing.T) {
	w, err := NewSequenceWindow(8)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Observe(10); !got.Accepted || !got.First || got.LostEstimate != 0 {
		t.Fatalf("first observation: %#v", got)
	}
	if got := w.Observe(13); !got.Accepted || got.LostEstimate != 2 {
		t.Fatalf("gap must report two missing sequences: %#v", got)
	}
	if got := w.Observe(11); !got.Accepted || !got.Reordered {
		t.Fatalf("late in-window sequence must be accepted as reordered: %#v", got)
	}
	if got := w.Observe(11); got.Accepted || !got.Duplicate {
		t.Fatalf("repeated sequence must be rejected as duplicate: %#v", got)
	}
	if highest, ok := w.Highest(); !ok || highest != 13 {
		t.Fatalf("highest = %d, %v; want 13, true", highest, ok)
	}
}

func TestSequenceWindowRejectsStaleOutsideBoundedHistory(t *testing.T) {
	w, err := NewSequenceWindow(4)
	if err != nil {
		t.Fatal(err)
	}
	w.Observe(10)
	w.Observe(14)
	got := w.Observe(10)
	if got.Accepted || !got.Stale || !got.Reordered {
		t.Fatalf("sequence outside window must fail closed as stale: %#v", got)
	}
	if got := w.Observe(13); !got.Accepted || !got.Reordered {
		t.Fatalf("in-window late sequence must still be accepted: %#v", got)
	}
}

func TestSequenceWindowResetsBoundedStateAfterLargeJump(t *testing.T) {
	w, err := NewSequenceWindow(4)
	if err != nil {
		t.Fatal(err)
	}
	w.Observe(1)
	got := w.Observe(100)
	if !got.Accepted || got.LostEstimate != 98 {
		t.Fatalf("large jump result: %#v", got)
	}
	if got := w.Observe(99); !got.Accepted || !got.Reordered {
		t.Fatalf("new-window sequence must be accepted: %#v", got)
	}
	if len(w.seen) != 4 {
		t.Fatalf("state grew beyond configured bound: %d", len(w.seen))
	}
}
