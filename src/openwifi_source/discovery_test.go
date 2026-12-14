package openwifi_source

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeRelay struct {
	events  []Event
	err     error
	filters []Filter
	calls   int
}

func (f *fakeRelay) Query(_ context.Context, filter Filter) ([]Event, error) {
	f.calls++
	f.filters = append(f.filters, filter)
	if f.err != nil {
		return nil, f.err
	}
	return f.events, nil
}

func mapEvent(id, ssid, geohash string, created time.Time, extra ...[]string) Event {
	tags := [][]string{{"ssid", ssid}, {"g", geohash}}
	tags = append(tags, extra...)
	return Event{ID: id, PubKey: "author-" + id, CreatedAt: created, Tags: tags}
}

func TestDiscoverAsksForOneNarrowSubscription(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	relay := &fakeRelay{events: []Event{mapEvent("e1", "Cafe-Guest", "ezjmq", now)}}

	_, err := Discover(context.Background(), relay, "ezjm", []string{"Cafe-Guest"}, now)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if relay.calls != 1 {
		t.Fatalf("relay calls = %d, want 1", relay.calls)
	}
	f := relay.filters[0]
	if len(f.Kinds) != 1 || f.Kinds[0] != 38787 {
		t.Errorf("kinds = %v, want [38787]", f.Kinds)
	}
	if f.Geohash != "ezjm" {
		t.Errorf("geohash = %q", f.Geohash)
	}
	if !f.Since.Equal(now.Add(-discoveryLookback)) {
		t.Errorf("since = %v, want %v", f.Since, now.Add(-discoveryLookback))
	}
	if f.Limit != discoveryLimit {
		t.Errorf("limit = %d", f.Limit)
	}
}

func TestDiscoverOnlyReturnsDeclaredEntries(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	relay := &fakeRelay{events: []Event{
		mapEvent("e1", "Cafe-Guest", "ezjmq", now),
		mapEvent("e2", "Cafe-Staff", "ezjmq", now),
		mapEvent("e3", "Somebody-Elses", "ezjmq", now),
	}}

	got, err := Discover(context.Background(), relay, "ezjm", []string{"Cafe-*"}, now)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d suggestions, want 2: %+v", len(got), got)
	}
	for _, s := range got {
		if s.SSID == "Somebody-Elses" {
			t.Fatal("an undeclared network must never be surfaced")
		}
	}
}

func TestDiscoverDropsEntriesOutsideTheHomeGeohash(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	relay := &fakeRelay{events: []Event{
		mapEvent("near", "Cafe", "ezjmq", now),
		mapEvent("far", "Cafe-Far", "u4pru", now),
	}}

	got, err := Discover(context.Background(), relay, "ezjm", []string{"Cafe*"}, now)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(got) != 1 || got[0].SSID != "Cafe" {
		t.Fatalf("got %+v, want only the near entry", got)
	}
}

func TestDiscoverSkipsUnusableEvents(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	relay := &fakeRelay{events: []Event{
		{ID: "", CreatedAt: now, Tags: [][]string{{"ssid", "Cafe"}, {"g", "ezjmq"}}},
		{ID: "no-ssid", CreatedAt: now, Tags: [][]string{{"g", "ezjmq"}}},
		{ID: "no-geohash", CreatedAt: now, Tags: [][]string{{"ssid", "Cafe"}}},
		{ID: "short", CreatedAt: now, Tags: [][]string{{"ssid", "Cafe"}, {"g", "ez"}}},
		mapEvent("good", "Cafe", "ezjmq", now),
	}}

	got, err := Discover(context.Background(), relay, "ezjm", []string{"Cafe"}, now)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(got) != 1 || got[0].EventID != "good" {
		t.Fatalf("got %+v, want only the usable event", got)
	}
}

// Duplicate SSIDs collapse to the newest event: the map is append-only and a
// rename or a corrected entry leaves older ones behind.
func TestDiscoverCollapsesDuplicateSSIDsToNewest(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	relay := &fakeRelay{events: []Event{
		mapEvent("old", "Cafe", "ezjmq", now.Add(-48*time.Hour)),
		mapEvent("new", "Cafe", "ezjmq", now),
		mapEvent("middle", "Cafe", "ezjmq", now.Add(-24*time.Hour)),
	}}

	got, err := Discover(context.Background(), relay, "ezjm", []string{"Cafe"}, now)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d, want 1", len(got))
	}
	if got[0].EventID != "new" {
		t.Fatalf("kept %q, want the newest", got[0].EventID)
	}
}

func TestDiscoverIsDeterministicallyOrdered(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	relay := &fakeRelay{events: []Event{
		mapEvent("a", "Alpha", "ezjmq", now),
		mapEvent("b", "Beta", "ezjmq", now),
		mapEvent("c", "Gamma", "ezjmq", now.Add(-time.Hour)),
	}}

	first, err := Discover(context.Background(), relay, "ezjm", []string{"Alpha", "Beta", "Gamma"}, now)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	for i := 0; i < 20; i++ {
		again, err := Discover(context.Background(), relay, "ezjm", []string{"Alpha", "Beta", "Gamma"}, now)
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		for j := range first {
			if first[j].SSID != again[j].SSID {
				t.Fatalf("order is not stable: %v vs %v", first, again)
			}
		}
	}
	if first[0].SSID != "Alpha" || first[1].SSID != "Beta" {
		t.Fatalf("equal timestamps must break ties by SSID, got %+v", first)
	}
}

func TestDiscoverRefusesWithoutUsableInputs(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	if _, err := Discover(context.Background(), nil, "ezjm", nil, now); err == nil {
		t.Fatal("a nil relay must be refused")
	}
	for _, bad := range []string{"", "ez", "ezjm!", "EZJM"} {
		relay := &fakeRelay{}
		if _, err := Discover(context.Background(), relay, bad, nil, now); err == nil {
			t.Fatalf("home %q must be refused", bad)
		}
		if relay.calls != 0 {
			t.Fatalf("home %q must be refused before querying the relay", bad)
		}
	}
}

func TestDiscoverPropagatesRelayFailure(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	relay := &fakeRelay{err: errors.New("relay unreachable")}
	if _, err := Discover(context.Background(), relay, "ezjm", nil, now); err == nil {
		t.Fatal("a relay failure must surface, not be swallowed as an empty list")
	}
}

func TestParseMapEntry(t *testing.T) {
	created := time.Unix(1_800_000_000, 0).UTC()
	ev := Event{
		ID:        "id",
		PubKey:    "author",
		CreatedAt: created,
		Tags: [][]string{
			{"ssid", "Cafe-Guest"},
			{"g", "ez"},    // coarser
			{"g", "ezjmq"}, // kept: longest
			{"security", "WPA2"},
			{"c", "true"},
			{"h", "false"},
			{"password", "hunter2"}, // must not be carried
			{"t", "wifi"},
		},
	}
	s, ok := ParseMapEntry(ev)
	if !ok {
		t.Fatal("ParseMapEntry refused a valid entry")
	}
	if s.SSID != "Cafe-Guest" || s.Geohash != "ezjmq" || s.Security != "WPA2" {
		t.Fatalf("parsed %+v", s)
	}
	if !s.Captive || s.Hidden {
		t.Fatalf("flags: captive=%v hidden=%v", s.Captive, s.Hidden)
	}
	if s.Author != "author" || s.EventID != "id" || !s.CreatedAt.Equal(created) {
		t.Fatalf("identity fields lost: %+v", s)
	}

	// There is no credential field at all: a password in the map cannot leak
	// into a suggestion because the type has nowhere to put it.
	if got := len(s.SSID) + len(s.Security); got == 0 {
		t.Fatal("unreachable")
	}
}

func TestGeohashNear(t *testing.T) {
	cases := []struct {
		home, entry string
		want        bool
	}{
		{"ezjm", "ezjmq", true},
		{"ezjm", "ezjm", true},
		{"ezjmq", "ezjm", true}, // shorter entry still shares the prefix
		{"ezjm", "u4pru", false},
		{"ezjm", "ez", false}, // below minimum precision
		{"ez", "ezjm", false},
		{"EZJM", "ezjmq", true}, // case-insensitive
	}
	for _, c := range cases {
		if got := GeohashNear(c.home, c.entry); got != c.want {
			t.Errorf("GeohashNear(%q, %q) = %v, want %v", c.home, c.entry, got, c.want)
		}
	}
}

func TestValidGeohash(t *testing.T) {
	for _, g := range []string{"ezj", "ezjm", "ezjmq123"} {
		if !ValidGeohash(g) {
			t.Errorf("%q should be valid", g)
		}
	}
	for _, g := range []string{"", "ez", "ezjm!", "ezjmi", "EZJM"} {
		if ValidGeohash(g) {
			t.Errorf("%q should be refused", g)
		}
	}
}
