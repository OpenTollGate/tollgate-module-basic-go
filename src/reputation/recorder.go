package reputation

import (
	"context"
	"time"

	"github.com/sirupsen/logrus"
)

var logger = logrus.WithField("module", "reputation")

// Recorder adapts the store to the observer seam of
// upstream_session_manager. It never returns an error to the caller: a
// reputation write must not fail a payment or a session, and a lost history
// entry is less important than the access path. Failures are logged.
type Recorder struct {
	store *Store
}

// NewRecorder wraps a store. A nil store yields a no-op recorder.
func NewRecorder(store *Store) *Recorder {
	return &Recorder{store: store}
}

// UpstreamSeen records that an upstream advertisement was seen.
func (r *Recorder) UpstreamSeen(pubkey, gatewayIP string, at time.Time) {
	if r == nil || r.store == nil {
		return
	}
	if err := r.store.RecordSeen(pubkey, gatewayIP, at); err != nil {
		logger.WithError(err).WithField("upstream", pubkey).Warn("cannot record upstream sighting")
	}
}

// PaymentSucceeded records a successful upstream purchase.
func (r *Recorder) PaymentSucceeded(pubkey string, sats, allotment uint64, at time.Time) {
	if r == nil || r.store == nil {
		return
	}
	if err := r.store.RecordPayment(pubkey, sats, allotment, at); err != nil {
		logger.WithError(err).WithField("upstream", pubkey).Warn("cannot record upstream payment")
	}
}

// UsageObserved records one usage poll.
func (r *Recorder) UsageObserved(pubkey string, usage, allotment uint64, pollErr error) {
	if r == nil || r.store == nil {
		return
	}
	if err := r.store.RecordUsage(pubkey, usage, allotment, pollErr, time.Now().UTC()); err != nil {
		logger.WithError(err).WithField("upstream", pubkey).Warn("cannot record upstream usage")
	}
}

// SessionEnded closes the session and flushes the history.
func (r *Recorder) SessionEnded(pubkey, reason string) {
	if r == nil || r.store == nil {
		return
	}
	if err := r.store.EndSession(pubkey, reason, time.Now().UTC()); err != nil {
		logger.WithError(err).WithField("upstream", pubkey).Warn("cannot record upstream session end")
	}
}

// FlushLoop persists the working set every interval. It returns when ctx is
// done. A long-running router can crash between session end and the next
// flush; the session end already flushes, this is the bound for long
// sessions.
func (r *Recorder) FlushLoop(ctx context.Context, interval time.Duration) {
	if r == nil || r.store == nil {
		return
	}
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := r.store.Flush(); err != nil {
				logger.WithError(err).Warn("cannot flush reputation history")
			}
		}
	}
}
