package upstream_session_manager

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSessionRecorder struct {
	seen     []string
	payments []struct {
		pubkey    string
		sats      uint64
		allotment uint64
	}
	usage []struct {
		pubkey    string
		usage     uint64
		allotment uint64
		err       error
	}
	ends []string
}

func (f *fakeSessionRecorder) UpstreamSeen(pubkey, gatewayIP string, at time.Time) {
	f.seen = append(f.seen, pubkey+"@"+gatewayIP)
}
func (f *fakeSessionRecorder) PaymentSucceeded(pubkey string, sats, allotment uint64, at time.Time) {
	f.payments = append(f.payments, struct {
		pubkey    string
		sats      uint64
		allotment uint64
	}{pubkey, sats, allotment})
}
func (f *fakeSessionRecorder) UsageObserved(pubkey string, usage, allotment uint64, pollErr error) {
	f.usage = append(f.usage, struct {
		pubkey    string
		usage     uint64
		allotment uint64
		err       error
	}{pubkey, usage, allotment, pollErr})
}
func (f *fakeSessionRecorder) SessionEnded(pubkey, reason string) {
	f.ends = append(f.ends, pubkey+":"+reason)
}

func TestUpstreamSessionStopRecordsTheReason(t *testing.T) {
	rec := &fakeSessionRecorder{}
	s := &UpstreamSession{pubkey: "upstream-key", recorder: rec}
	s.stop("disconnect")
	require.Len(t, rec.ends, 1)
	assert.Equal(t, "upstream-key:disconnect", rec.ends[0])
}

func TestUpstreamSessionStopWithoutRecorderIsSilent(t *testing.T) {
	s := &UpstreamSession{pubkey: "upstream-key"}
	s.stop("disconnect")
	s.Stop()
}

func TestUsageTrackerObserverReceivesPollResult(t *testing.T) {
	rec := &fakeSessionRecorder{}
	tracker := NewUpstreamUsageTracker("10.0.0.1", 10, func(string, uint64) error { return nil })
	tracker.SetObserver(func(usage, allotment uint64, pollErr error) {
		rec.UsageObserved("upstream-key", usage, allotment, pollErr)
	})

	tracker.observe(42, 100, nil)
	require.Len(t, rec.usage, 1)
	assert.Equal(t, "upstream-key", rec.usage[0].pubkey)
	assert.Equal(t, uint64(42), rec.usage[0].usage)
	assert.Equal(t, uint64(100), rec.usage[0].allotment)
	assert.NoError(t, rec.usage[0].err)

	cause := assert.AnError
	tracker.observe(0, 0, cause)
	require.Len(t, rec.usage, 2)
	assert.ErrorIs(t, rec.usage[1].err, cause)
}

func TestUsageTrackerObserverCanBeCleared(t *testing.T) {
	called := 0
	tracker := NewUpstreamUsageTracker("10.0.0.1", 10, func(string, uint64) error { return nil })
	tracker.SetObserver(func(uint64, uint64, error) { called++ })
	tracker.observe(1, 1, nil)
	tracker.SetObserver(nil)
	tracker.observe(2, 2, nil)
	assert.Equal(t, 1, called)
}
