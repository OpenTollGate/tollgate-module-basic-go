package exitproto

import (
	"context"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type emptySource struct{}

func (emptySource) Certificates(context.Context, string, int64, int64) ([]*nostr.Event, error) {
	return nil, nil
}
func (emptySource) Reports(context.Context, string, int64) ([]*nostr.Event, error) { return nil, nil }
func (emptySource) Proofs(context.Context, string, int64) ([]*nostr.Event, error)  { return nil, nil }

func TestFilters(t *testing.T) {
	exit := "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
	cert := CertificateFilter(exit, 100, 200)
	assert.Equal(t, []int{30078}, cert.Kinds)
	assert.Equal(t, []string{exit}, cert.Authors)
	assert.Equal(t, []string{TTag}, cert.Tags["t"])
	require.NotNil(t, cert.Since)
	require.NotNil(t, cert.Until)

	report := ReportFilter(exit, 100)
	assert.Equal(t, []string{exit}, report.Tags["p"])
	assert.Equal(t, []string{ReportT}, report.Tags["t"])
	require.NotNil(t, report.Since)

	proof := ProofFilter(exit, 100)
	assert.Equal(t, []int{ProofKind}, proof.Kinds)
	assert.Equal(t, []string{exit}, proof.Authors)

	name := NameFilter([]string{"aa", "bb"}, 100)
	assert.Equal(t, []string{NamedT + ":aa", NamedT + ":bb"}, name.Tags["d"])
}

func TestRelay_QueryRejectsEmptyURL(t *testing.T) {
	_, err := Relay{}.Query(context.Background(), nostr.Filters{{Kinds: []int{30078}}})
	assert.Error(t, err)
}

func TestReader_EmptySource(t *testing.T) {
	exit := "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
	reader := Reader{Source: emptySource{}}
	now := uint64(time.Now().Unix())
	rep, err := reader.ReadExit(context.Background(), exit, now)
	require.NoError(t, err)
	require.NotNil(t, rep)
	assert.Equal(t, exit, rep.Exit)
	assert.Empty(t, rep.Certificates)
	assert.Empty(t, rep.Reports)
	assert.Equal(t, 0, rep.Summary.Count)
	assert.False(t, rep.AgeShown)
}

func TestReader_RejectsBadExit(t *testing.T) {
	reader := Reader{Source: emptySource{}}
	_, err := reader.ReadExit(context.Background(), "not-a-key", uint64(time.Now().Unix()))
	assert.Error(t, err)
}

func TestReader_NoSource(t *testing.T) {
	_, err := (Reader{}).ReadExit(context.Background(), "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a", 1)
	assert.Error(t, err)
}

type fakeQuerier struct {
	events []*nostr.Event
	err    error
	got    nostr.Filters
}

func (f *fakeQuerier) Query(_ context.Context, filters nostr.Filters) ([]*nostr.Event, error) {
	f.got = filters
	return f.events, f.err
}

func event(id string) *nostr.Event { return &nostr.Event{ID: id, Kind: 30078} }

func TestRelaySource_DedupesAndSkipsFailures(t *testing.T) {
	a := &fakeQuerier{events: []*nostr.Event{event("a"), event("b")}}
	b := &fakeQuerier{events: []*nostr.Event{event("b"), event("c")}}
	c := &fakeQuerier{err: assert.AnError}
	source := RelaySource{Relays: []Querier{a, b, c}}
	events, err := source.Reports(context.Background(), "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a", 100)
	require.NoError(t, err)
	assert.Len(t, events, 3)
	assert.Equal(t, "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a", a.got[0].Tags["p"][0])
}
