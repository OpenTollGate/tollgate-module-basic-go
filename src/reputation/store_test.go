package reputation

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "reputation.db")
	s, err := Open(path)
	require.NoError(t, err)
	return s, path
}

func TestStore_RoundTripPersistsSessionAndPackage(t *testing.T) {
	s, path := openTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	pub := "aa11"

	require.NoError(t, s.RecordSeen(pub, "10.0.0.1", now))
	require.NoError(t, s.RecordPayment(pub, 50, 1000, now.Add(time.Second)))
	require.NoError(t, s.RecordUsage(pub, 10, 1000, nil, now.Add(2*time.Second)))
	require.NoError(t, s.RecordUsage(pub, 20, 1000, nil, now.Add(3*time.Second)))
	require.NoError(t, s.EndSession(pub, "disconnect", now.Add(10*time.Second)))

	u, ok := s.Get(pub)
	require.True(t, ok)
	assert.Equal(t, "10.0.0.1", u.GatewayIP)
	assert.False(t, u.KnownSince.IsZero())
	require.Len(t, u.Sessions, 1)
	session := u.Sessions[0]
	assert.True(t, session.Reached)
	assert.Equal(t, uint64(2000), session.ConnectMS)
	assert.Equal(t, uint64(20), session.Usage)
	assert.Equal(t, uint64(10), session.Seconds)
	assert.Equal(t, "disconnect", session.Reason)
	assert.Equal(t, uint64(50), session.PaidSats)
	require.Len(t, u.Packages, 1)
	assert.True(t, u.Packages[0].Over)
	assert.True(t, u.Packages[0].Served)
	assert.Equal(t, uint64(50), u.Packages[0].PaidSats)
	assert.Equal(t, uint64(1000), u.Packages[0].Allotment)

	require.NoError(t, s.Close())

	reopened, err := Open(path)
	require.NoError(t, err)
	defer reopened.Close()
	got, ok := reopened.Get(pub)
	require.True(t, ok)
	require.Len(t, got.Sessions, 1)
	assert.Equal(t, session.Start, got.Sessions[0].Start)
	assert.Equal(t, session.End, got.Sessions[0].End)
	assert.Equal(t, uint64(20), got.Sessions[0].Usage)
	require.Len(t, got.Packages, 1)
	assert.True(t, got.Packages[0].Over)
}

func TestStore_DropsOnlyCountAfterReach(t *testing.T) {
	s, _ := openTestStore(t)
	defer s.Close()
	now := time.Now().UTC()
	pub := "bb22"
	require.NoError(t, s.RecordSeen(pub, "10.0.0.2", now))

	require.NoError(t, s.RecordUsage(pub, 0, 0, assert.AnError, now.Add(time.Second)))
	u, _ := s.Get(pub)
	assert.Equal(t, uint64(0), u.Sessions[0].Drops, "a failed poll before any success is not a drop")

	require.NoError(t, s.RecordUsage(pub, 5, 100, nil, now.Add(2*time.Second)))
	require.NoError(t, s.RecordUsage(pub, 5, 100, assert.AnError, now.Add(3*time.Second)))
	u, _ = s.Get(pub)
	assert.Equal(t, uint64(1), u.Sessions[0].Drops)
}

func TestStore_RecordUsageForUnknownUpstreamIsIgnored(t *testing.T) {
	s, _ := openTestStore(t)
	defer s.Close()
	require.NoError(t, s.RecordUsage("missing", 1, 1, nil, time.Now()))
}

func TestStore_RejectsEmptyKey(t *testing.T) {
	s, _ := openTestStore(t)
	defer s.Close()
	assert.Error(t, s.RecordSeen("", "", time.Now()))
	assert.Error(t, s.RecordPayment("", 1, 1, time.Now()))
}

func TestStore_MarkPackageUnservedMakesAvoid(t *testing.T) {
	s, _ := openTestStore(t)
	defer s.Close()
	now := time.Now().UTC()
	pub := "cc33"
	require.NoError(t, s.RecordSeen(pub, "10.0.0.3", now))
	require.NoError(t, s.RecordPayment(pub, 100, 1000, now.Add(time.Second)))
	require.NoError(t, s.RecordUsage(pub, 1, 1000, nil, now.Add(2*time.Second)))
	u, _ := s.Get(pub)
	require.Len(t, u.Packages, 1)
	id := u.Packages[0].ID

	require.NoError(t, s.MarkPackageUnserved(pub, id, 60))
	require.NoError(t, s.EndSession(pub, "disconnect", now.Add(time.Minute)))

	assert.Equal(t, StateAvoid, s.Judge(pub, now.Add(time.Hour)))
	u, _ = s.Get(pub)
	assert.False(t, u.Packages[0].Served)
	assert.Equal(t, uint64(60), u.Packages[0].UnservedSeconds)

	assert.Error(t, s.MarkPackageUnserved(pub, "no-such-package", 1))
}

func TestStore_RetentionCaps(t *testing.T) {
	s, _ := openTestStore(t)
	defer s.Close()
	base := time.Now().UTC().Add(-2 * time.Hour)
	pub := "dd44"

	for i := 0; i < maxSessions+10; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		require.NoError(t, s.RecordSeen(pub, "10.0.0.4", at))
		require.NoError(t, s.RecordUsage(pub, 1, 100, nil, at.Add(500*time.Millisecond)))
		require.NoError(t, s.EndSession(pub, "cycle", at.Add(time.Second)))
	}
	u, _ := s.Get(pub)
	assert.LessOrEqual(t, len(u.Sessions), maxSessions)

	for i := 0; i < maxUpstreams+10; i++ {
		p := "up-" + string(rune('a'+i%26)) + time.Now().Format("150405") + string(rune('a'+i/26))
		require.NoError(t, s.RecordSeen(p, "10.1.0.1", base.Add(time.Duration(i)*time.Second)))
	}
	require.NoError(t, s.Flush())
	assert.LessOrEqual(t, len(s.List()), maxUpstreams)

	// A package older than the 90-day window is pruned.
	old := time.Now().UTC().Add(-100 * 24 * time.Hour)
	require.NoError(t, s.RecordPayment(pub, 1, 1, old))
	require.NoError(t, s.Flush())
	u, _ = s.Get(pub)
	for _, pkg := range u.Packages {
		assert.False(t, pkg.At.Before(time.Now().UTC().Add(-packageRetention)), "old package %s survived", pkg.ID)
	}
}

func TestStore_NewSessionAfterEnd(t *testing.T) {
	s, _ := openTestStore(t)
	defer s.Close()
	now := time.Now().UTC()
	pub := "ee55"
	require.NoError(t, s.RecordSeen(pub, "10.0.0.5", now))
	require.NoError(t, s.RecordUsage(pub, 1, 10, nil, now.Add(time.Second)))
	require.NoError(t, s.EndSession(pub, "disconnect", now.Add(2*time.Second)))
	require.NoError(t, s.RecordSeen(pub, "10.0.0.5", now.Add(time.Minute)))
	u, _ := s.Get(pub)
	require.Len(t, u.Sessions, 2)
	assert.False(t, u.Sessions[1].Reached)
	assert.True(t, u.Sessions[1].End.IsZero())
}

func TestRecorder_NilIsNoOp(t *testing.T) {
	var r *Recorder
	r.UpstreamSeen("a", "b", time.Now())
	r.PaymentSucceeded("a", 1, 1, time.Now())
	r.UsageObserved("a", 1, 1, nil)
	r.SessionEnded("a", "x")
	r.FlushLoop(context.Background(), time.Millisecond)

	n := NewRecorder(nil)
	n.UpstreamSeen("a", "b", time.Now())
}

func TestRecorder_EndFlushes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reputation.db")
	store, err := Open(path)
	require.NoError(t, err)
	rec := NewRecorder(store)
	pub := "ff66"
	now := time.Now().UTC()
	rec.UpstreamSeen(pub, "10.0.0.6", now)
	rec.PaymentSucceeded(pub, 10, 100, now.Add(time.Second))
	rec.UsageObserved(pub, 1, 100, nil)
	rec.SessionEnded(pub, "disconnect")

	// EndSession flushed; a second store opens the file and sees the session.
	require.NoError(t, store.Close())
	reopened, err := Open(path)
	require.NoError(t, err)
	defer reopened.Close()
	u, ok := reopened.Get(pub)
	require.True(t, ok)
	require.Len(t, u.Sessions, 1)
	assert.False(t, u.Sessions[0].End.IsZero())
}

func TestRecorder_FlushLoopStopsOnCancel(t *testing.T) {
	s, _ := openTestStore(t)
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewRecorder(s).FlushLoop(ctx, 5*time.Millisecond)
		close(done)
	}()
	time.Sleep(15 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("FlushLoop did not stop on context cancellation")
	}
}
