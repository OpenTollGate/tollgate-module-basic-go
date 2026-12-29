package fips_carrier

import "fmt"

// MaxSequenceWindow bounds retained duplicate-detection state. The carrier must
// never let an unauthenticated peer grow memory by sending arbitrary sequence
// values.
const MaxSequenceWindow = 1024

// SequenceResult reports what one authenticated datagram means to the caller.
// It never retransmits or hides reordering; those decisions belong to the
// explicit transport/rollback owner.
type SequenceResult struct {
	Accepted     bool   `json:"accepted"`
	First        bool   `json:"first,omitempty"`
	Duplicate    bool   `json:"duplicate,omitempty"`
	Reordered    bool   `json:"reordered,omitempty"`
	Stale        bool   `json:"stale,omitempty"`
	LostEstimate uint64 `json:"lost_estimate,omitempty"`
}

// SequenceWindow keeps fixed-size state for duplicate and reorder detection.
// It is not safe for concurrent use; callers serialize datagram delivery.
type SequenceWindow struct {
	size        uint64
	highest     uint64
	initialized bool
	seen        []bool
}

func NewSequenceWindow(size int) (*SequenceWindow, error) {
	if size < 1 || size > MaxSequenceWindow {
		return nil, fmt.Errorf("fips_carrier: sequence window must be 1..%d", MaxSequenceWindow)
	}
	return &SequenceWindow{size: uint64(size), seen: make([]bool, size)}, nil
}

// Observe records seq and returns its disposition. Sequence numbers are
// absolute per carrier session; gaps are surfaced as LostEstimate, while a
// later arrival of a skipped sequence is accepted as reordered if still inside
// the window.
func (w *SequenceWindow) Observe(seq uint64) SequenceResult {
	if w == nil || w.size == 0 {
		return SequenceResult{Stale: true}
	}
	if !w.initialized {
		w.initialized = true
		w.highest = seq
		w.seen[seq%w.size] = true
		return SequenceResult{Accepted: true, First: true}
	}
	if seq > w.highest {
		delta := seq - w.highest
		lost := delta - 1
		if delta >= w.size {
			// The ring no longer identifies any previous sequence; bounded
			// state is reset rather than growing to cover an arbitrary jump.
			for i := range w.seen {
				w.seen[i] = false
			}
		}
		w.highest = seq
		w.seen[seq%w.size] = true
		return SequenceResult{Accepted: true, LostEstimate: lost}
	}
	age := w.highest - seq
	if age >= w.size {
		return SequenceResult{Stale: true, Reordered: true}
	}
	idx := seq % w.size
	if w.seen[idx] {
		return SequenceResult{Duplicate: true}
	}
	w.seen[idx] = true
	return SequenceResult{Accepted: true, Reordered: true}
}

// Highest returns the highest sequence observed so far.
func (w *SequenceWindow) Highest() (uint64, bool) {
	if w == nil || !w.initialized {
		return 0, false
	}
	return w.highest, true
}
