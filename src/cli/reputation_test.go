package cli

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation"
	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamReputation_NoStore(t *testing.T) {
	s := &CLIServer{}
	resp := s.handleUpstreamCommand([]string{"reputation"}, nil)
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "not available")
}

func TestUpstreamReputation_ListsLocalStates(t *testing.T) {
	store, err := reputation.Open(filepath.Join(t.TempDir(), "reputation.db"))
	require.NoError(t, err)
	defer store.Close()
	now := time.Now().UTC().Truncate(time.Second)

	// Worked: one reached session.
	require.NoError(t, store.RecordSeen("worked-key", "10.0.0.1", now))
	require.NoError(t, store.RecordPayment("worked-key", 50, 1000, now.Add(time.Second)))
	require.NoError(t, store.RecordUsage("worked-key", 10, 1000, nil, now.Add(2*time.Second)))
	require.NoError(t, store.EndSession("worked-key", "disconnect", now.Add(3*time.Second)))

	// Avoid: three unreached sessions over two days.
	for i, at := range []time.Time{now.Add(-48 * time.Hour), now.Add(-47 * time.Hour), now.Add(-24 * time.Hour)} {
		require.NoError(t, store.RecordSeen("avoid-key", "10.0.0.2", at))
		require.NoError(t, store.RecordUsage("avoid-key", 0, 0, assert.AnError, at.Add(time.Second)))
		require.NoError(t, store.EndSession("avoid-key", "disconnect", at.Add(2*time.Second)))
		_ = i
	}

	s := &CLIServer{reputation: store}
	resp := s.handleUpstreamCommand([]string{"reputation"}, nil)
	require.True(t, resp.Success, resp.Error)
	rows, ok := resp.Data.([]UpstreamReputation)
	require.True(t, ok)
	require.Len(t, rows, 2)

	states := map[string]UpstreamReputation{}
	for _, row := range rows {
		states[row.Pubkey] = row
	}
	assert.Equal(t, "worked", states["worked-key"].State)
	assert.Equal(t, 1, states["worked-key"].Sessions)
	assert.Equal(t, 1, states["worked-key"].Reached)
	assert.Equal(t, uint64(50), states["worked-key"].PaidSats)

	assert.Equal(t, "avoid", states["avoid-key"].State)
	assert.Equal(t, 3, states["avoid-key"].Sessions)
	assert.Equal(t, 0, states["avoid-key"].Reached)
}

type fakeReputationSource struct {
	err error
}

func (f fakeReputationSource) Certificates(context.Context, string, int64, int64) ([]*nostr.Event, error) {
	return nil, f.err
}
func (f fakeReputationSource) Reports(context.Context, string, int64) ([]*nostr.Event, error) {
	return nil, f.err
}
func (f fakeReputationSource) Proofs(context.Context, string, int64) ([]*nostr.Event, error) {
	return nil, f.err
}

func TestUpstreamReputation_RelaySource(t *testing.T) {
	store, err := reputation.Open(filepath.Join(t.TempDir(), "reputation.db"))
	require.NoError(t, err)
	defer store.Close()
	now := time.Now().UTC()
	pub := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	require.NoError(t, store.RecordSeen(pub, "10.0.0.1", now))
	require.NoError(t, store.RecordUsage(pub, 1, 100, nil, now.Add(time.Second)))
	require.NoError(t, store.EndSession(pub, "disconnect", now.Add(2*time.Second)))

	s := &CLIServer{reputation: store, reputationSource: fakeReputationSource{}}
	resp := s.handleUpstreamCommand([]string{"reputation"}, map[string]string{"relays": "wss://relay.example"})
	require.True(t, resp.Success, resp.Error)
	rows := resp.Data.([]UpstreamReputation)
	require.Len(t, rows, 1)
	assert.Equal(t, "worked", rows[0].State)
	assert.Empty(t, rows[0].ReportError)

	s.reputationSource = fakeReputationSource{err: assert.AnError}
	resp = s.handleUpstreamCommand([]string{"reputation"}, map[string]string{"relays": "wss://relay.example"})
	require.True(t, resp.Success, resp.Error)
	rows = resp.Data.([]UpstreamReputation)
	require.Len(t, rows, 1)
	assert.Contains(t, rows[0].ReportError, "assert.AnError")
}
