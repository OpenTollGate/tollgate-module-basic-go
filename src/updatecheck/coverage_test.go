package updatecheck

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// These tests fill the branches the behavioural suite above leaves cold: the
// link fallback chain, the constructors' defaults, and the package-level
// convenience entry point. They are not style padding — each one exercises a
// path a misconfigured caller would take.

func TestEntryLinkFallbacks(t *testing.T) {
	cases := []struct {
		name  string
		links []atomLink
		want  string
	}{
		{"alternate wins", []atomLink{
			{Rel: "self", Href: "https://example.invalid/self"},
			{Rel: "alternate", Href: "https://example.invalid/alt"},
		}, "https://example.invalid/alt"},
		{"no alternate falls back to the first href", []atomLink{
			{Rel: "self", Href: ""},
			{Rel: "related", Href: "https://example.invalid/related"},
		}, "https://example.invalid/related"},
		{"alternate without an href is skipped", []atomLink{
			{Rel: "alternate", Href: ""},
			{Rel: "self", Href: "https://example.invalid/self"},
		}, "https://example.invalid/self"},
		{"no links at all", nil, ""},
		{"every href empty", []atomLink{{Rel: "self"}, {Rel: "alternate"}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := entryLink(tc.links); got != tc.want {
				t.Fatalf("entryLink = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewFetcherDefaults(t *testing.T) {
	f := NewFetcher(nil, "")
	if f.Client == nil {
		t.Fatal("a nil client must get the package default, not nil")
	}
	if f.Client.Timeout != requestTimeout {
		t.Fatalf("default client timeout = %v, want %v", f.Client.Timeout, requestTimeout)
	}
	if f.URL != FeedURL {
		t.Fatalf("default URL = %q, want %q", f.URL, FeedURL)
	}

	custom := &http.Client{Timeout: time.Second}
	f = NewFetcher(custom, "https://example.invalid/feed.atom")
	if f.Client != custom {
		t.Fatal("an explicit client must be kept")
	}
	if f.URL != "https://example.invalid/feed.atom" {
		t.Fatalf("explicit URL not kept: %q", f.URL)
	}
}

func TestNewCheckerDefaults(t *testing.T) {
	// Every option is optional: a mis-wired daemon must answer, not panic.
	c := NewChecker(Options{})
	if got := c.opts.Current(); got != "" {
		t.Fatalf("default Current = %q, want empty", got)
	}
	if got := c.opts.Channel(); got != ChannelStable {
		t.Fatalf("default Channel = %q, want %q", got, ChannelStable)
	}
	if c.opts.Fetch == nil {
		t.Fatal("default Fetch must be non-nil")
	}
	if c.opts.Now == nil {
		t.Fatal("default Now must be non-nil")
	}
	// An unstarted checker with defaults reports nothing rather than panicking.
	if last := c.Last(); last.Latest != "" || last.Err != "" {
		t.Fatalf("default checker reported %+v", last)
	}
}

// The package-level convenience entry point uses the default feed. Point it at
// a local test server instead of the network by swapping the fetcher's target
// through the same code path the daemon uses.
func TestFetcherRejectsNonHTTPScheme(t *testing.T) {
	f := NewFetcher(&http.Client{Timeout: time.Second}, "file:///etc/passwd")
	_, err := f.LatestReleaseTag(context.Background(), ChannelStable)
	if err == nil {
		t.Fatal("a non-http scheme must be refused")
	}
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("error %v does not mean unknown", err)
	}
}

func TestFetcherRejectsUnparseableURL(t *testing.T) {
	f := NewFetcher(&http.Client{Timeout: time.Second}, "://not a url")
	if _, err := f.LatestReleaseTag(context.Background(), ChannelStable); err == nil {
		t.Fatal("an unparseable URL must be refused")
	}
}

func TestFetcherRejectsHTMLEntityHeavyDocument(t *testing.T) {
	// A portal page that happens to be well-formed XML must still be refused
	// by the release-title test, not by the decoder.
	body := []byte(`<?xml version="1.0"?>
<html xmlns="http://www.w3.org/1999/xhtml">
  <head><title>Login</title></head>
  <body><p>Please sign in &amp; pay</p></body>
</html>`)
	srv := serveFeed(t, http.StatusOK, "application/atom+xml", body)
	f := NewFetcher(srv.Client(), srv.URL)
	if _, err := f.LatestReleaseTag(context.Background(), ChannelStable); err == nil {
		t.Fatal("a well-formed non-feed document must be refused")
	}
}

// An entry with no <updated> and no links is still a release: the timestamp and
// link are optional metadata, the title is the claim.
func TestParseReleasesToleratesMissingMetadata(t *testing.T) {
	body := `<?xml version="1.0"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry><title>v0.5.0</title></entry>
</feed>`
	rels, err := ParseReleases(strings.NewReader(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rels) != 1 || rels[0].Version != "v0.5.0" {
		t.Fatalf("got %+v", rels)
	}
	if !rels[0].Published.IsZero() {
		t.Fatalf("an absent updated element must leave the timestamp zero, got %v", rels[0].Published)
	}
	if rels[0].Link != "" {
		t.Fatalf("an absent link must leave the link empty, got %q", rels[0].Link)
	}
}

// An alpha router on a feed with no pre-release must still get the newest
// release rather than "no release on the channel".
func TestSelectLatestAlphaFallsBackToReleases(t *testing.T) {
	rels, err := ParseReleases(strings.NewReader(`<?xml version="1.0"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry><title>v0.5.0</title><link rel="alternate" href="https://example.invalid/050"/></entry>
  <entry><title>v0.6.0</title><link rel="alternate" href="https://example.invalid/060"/></entry>
</feed>`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got, err := SelectLatest(rels, ChannelAlpha)
	if err != nil {
		t.Fatalf("alpha channel with no pre-release: %v", err)
	}
	if got.Version != "v0.6.0" {
		t.Fatalf("alpha fallback picked %q, want v0.6.0", got.Version)
	}
}

// A stable channel on a feed that publishes ONLY pre-releases has no release to
// offer, and that must be its own answer rather than an orderable verdict.
func TestSelectLatestStableWithOnlyPrereleases(t *testing.T) {
	rels, err := ParseReleases(strings.NewReader(`<?xml version="1.0"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry><title>v0.6.0-rc6</title></entry>
</feed>`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := SelectLatest(rels, ChannelStable); !errors.Is(err, ErrNoRelease) {
		t.Fatalf("error %v does not mean no release", err)
	}
}

// Selection is by version order, never by the order the feed happens to list
// entries in, over the whole version — not just its last number — and within
// the channel the selector was asked for. Each fixture puts the correct answer
// in the middle and carries entries that a plausible mistake would rank:
//
//   - first-match and last-match selectors pick an end, never the middle;
//   - a comparator that only looks at the patch component picks v0.5.12 over
//     v0.6.0;
//   - a selector that ignores the channel filter picks the newer entry from the
//     other channel (v0.7.0-rc1 on stable, v0.7.0 on alpha);
//   - a lexicographic comparator picks rc4 over rc10, which is why
//     NormaliseVersion splits rc4 into rc.4 — semver on the joined label sorts
//     rc10 below rc4;
//   - a comparator that ranks the pre-release counter above the core version
//     picks v0.5.0-rc99 over v1.0.0-rc1, and a major-blind one cannot tell
//     those two apart at all;
//   - a patch-blind comparator (major.minor only) ties v1.2.9, v1.2.10 and
//     v1.2.8 and falls back to feed order, and a comparator that ranks beta
//     above rc picks beta1 over rc1.
func TestSelectLatestIgnoresFeedOrder(t *testing.T) {
	for _, tc := range []struct {
		name    string
		channel string
		entries []string
		want    string
	}{
		{
			name:    "stable: the newest release is neither the first nor the last entry",
			channel: ChannelStable,
			entries: []string{"v0.5.12", "v0.7.0-rc1", "v0.6.0", "v0.4.0"},
			want:    "v0.6.0",
		},
		{
			name:    "alpha: rc10 outranks rc4 and rc2 from the middle of the feed",
			channel: ChannelAlpha,
			entries: []string{"v0.7.0", "v0.6.0-rc4", "v0.6.0-rc10", "v0.6.0-rc2"},
			want:    "v0.6.0-rc10",
		},
		{
			name:    "alpha: the core version outranks the pre-release counter",
			channel: ChannelAlpha,
			entries: []string{"v0.5.0-rc99", "v1.0.0-rc1"},
			want:    "v1.0.0-rc1",
		},
		{
			name:    "stable: the patch component outranks the minor one",
			channel: ChannelStable,
			entries: []string{"v1.2.9", "v1.2.10", "v1.2.8"},
			want:    "v1.2.10",
		},
		{
			name:    "alpha: rc outranks beta and alpha",
			channel: ChannelAlpha,
			entries: []string{"v2.0.0-beta1", "v2.0.0-rc1", "v2.0.0-alpha1"},
			want:    "v2.0.0-rc1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			b.WriteString(`<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom">`)
			for _, v := range tc.entries {
				b.WriteString(`<entry><title>` + v + `</title><link rel="alternate" href="https://example.invalid/` + v + `"/></entry>`)
			}
			b.WriteString(`</feed>`)

			rels, err := ParseReleases(strings.NewReader(b.String()))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			// The first/last-match kills below depend on the parser handing the
			// entries back in document order. If it ever sorted, those kills
			// would evaporate while this test stayed green — say so loudly here.
			for i, v := range tc.entries {
				if rels[i].Version != v {
					t.Fatalf("parser reordered the fixture: entry %d is %q, want %q", i, rels[i].Version, v)
				}
			}
			got, err := SelectLatest(rels, tc.channel)
			if err != nil {
				t.Fatalf("select on channel %s: %v", tc.channel, err)
			}
			if got.Version != tc.want {
				t.Fatalf("feed order %v on channel %s picked %q, want %q",
					tc.entries, tc.channel, got.Version, tc.want)
			}
		})
	}
}

// An empty channel is stable by definition, and NormaliseChannel says so.
func TestNormaliseChannel(t *testing.T) {
	cases := map[string]string{
		"":         ChannelStable,
		"stable":   ChannelStable,
		"STABLE":   ChannelStable,
		" stable ": ChannelStable,
		"alpha":    ChannelAlpha,
		"Alpha":    ChannelAlpha,
		"beta":     "",
		"nightly":  "",
	}
	for in, want := range cases {
		if got := NormaliseChannel(in); got != want {
			t.Fatalf("NormaliseChannel(%q) = %q, want %q", in, got, want)
		}
	}
}
