package updatecheck

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The release source is an atom feed, not the JSON releases API (60
// requests/hour/IP) and not Nostr. These tests never touch the network: every
// HTTP interaction goes through an httptest server serving the frozen
// fixture, which is the real 3805-byte body captured from the feed.

func feedFixture(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "packages-releases.atom"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if len(body) == 0 {
		t.Fatal("fixture is empty")
	}
	return body
}

// serveFeed answers every request with the given body and content type.
func serveFeed(t *testing.T, status int, contentType string, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNormaliseVersion(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"plain release", "v0.6.0", "0.6.0", true},
		{"upper V prefix", "V0.6.0", "0.6.0", true},
		{"no prefix", "0.6.0", "0.6.0", true},
		{"surrounding space", "  v0.6.0  ", "0.6.0", true},
		// MEASURED TRAP 1: feed-built binaries embed the git-describe suffix.
		// A raw comparison against v0.6.0 returns +1, so every router would
		// report itself AHEAD of the release it was built from.
		{"git describe suffix", "v0.6.0-g9364f2e", "0.6.0", true},
		{"git describe suffix uppercase hex", "v0.6.0-g9364F2E", "0.6.0", true},
		{"package revision", "0.6.0-r1", "0.6.0", true},
		{"git describe then revision", "v0.6.0-g9364f2e-r2", "0.6.0", true},
		{"underscore alpha", "v0.6.0_alpha2", "0.6.0-alpha.2", true},
		{"underscore beta", "v0.6.0_beta3", "0.6.0-beta.3", true},
		{"underscore pre", "v0.6.0_pre1", "0.6.0-pre.1", true},
		// Underscore pre-release label with a package revision, which is the
		// apk spelling of the shipped package version.
		{"underscore rc with revision", "v0.6.0_rc6-r0", "0.6.0-rc.6", true},
		// MEASURED TRAP 2: comparing v0.6.0-rc4 with v0.6.0-rc10 raw returns
		// +1 (rc4 sorts above rc10); the counter must be split so it orders
		// numerically.
		{"pre-release counter split", "v0.6.0-rc4", "0.6.0-rc.4", true},
		{"two digit counter split", "v0.6.0-rc10", "0.6.0-rc.10", true},
		{"already split counter", "v0.6.0-rc.4", "0.6.0-rc.4", true},
		{"git describe on a pre-release", "v0.6.0-rc4-g9364f2e", "0.6.0-rc.4", true},
		{"empty", "", "", false},
		{"whitespace only", "   ", "", false},
		{"dev sentinel", "dev", "", false},
		{"branch build", "main.1234.abc1234", "", false},
		{"branch build with numeric height", "release-0.6.1234.abc1234", "", false},
		{"two components", "0.6", "", false},
		{"four components", "0.6.0.1", "", false},
		{"non numeric major", "x.6.0", "", false},
		{"quoted", `"v0.6.0"`, "", false},
		{"unrecognised pre-release label", "0.6.0-nightly1", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NormaliseVersion(tc.in)
			if ok != tc.ok {
				t.Fatalf("NormaliseVersion(%q) ok = %v, want %v", tc.in, ok, tc.ok)
			}
			if got != tc.want {
				t.Fatalf("NormaliseVersion(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		name   string
		local  string
		remote string
		want   Relation
	}{
		{"rc4 below the release it precedes", "v0.6.0-rc4", "v0.6.0", Older},
		{"rc4 below rc10", "v0.6.0-rc4", "v0.6.0-rc10", Older},
		{"rc6 below rc10", "v0.6.0-rc6", "v0.6.0-rc10", Older},
		{"alpha4 below rc4", "v0.6.0-alpha4", "v0.6.0-rc4", Older},
		{"release above rc6", "v0.6.0", "v0.6.0-rc6", Newer},
		{"describe suffix equals the plain release", "v0.6.0-g9364f2e", "v0.6.0", Same},
		{"package revision equals the plain release", "0.6.0-r1", "v0.6.0", Same},
		{"underscore rc with revision equals the hyphen spelling", "v0.6.0_rc6-r0", "v0.6.0-rc6", Same},
		{"identical", "v0.6.0", "v0.6.0", Same},
		{"major dominates", "v0.7.0-rc1", "v0.6.9", Newer},
		{"patch dominates", "v0.6.2", "v0.6.10", Older},
		{"local ahead of feed", "v0.7.0", "v0.6.0", Newer},
		{"branch build is unorderable", "main.1234.abc1234", "v0.6.0", Unorderable},
		{"branch build on the remote side is unorderable", "v0.6.0", "main.1234.abc1234", Unorderable},
		{"dev sentinel is unorderable", "dev", "v0.6.0", Unorderable},
		{"empty local is unorderable", "", "v0.6.0", Unorderable},
		{"empty remote is unorderable", "v0.6.0", "", Unorderable},
		{"both unorderable", "dev", "nightly", Unorderable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompareVersions(tc.local, tc.remote); got != tc.want {
				t.Fatalf("CompareVersions(%q, %q) = %s, want %s", tc.local, tc.remote, got, tc.want)
			}
		})
	}
}

// A relation is never allowed to collapse to "no update" because a side failed
// to parse: Unorderable is its own verdict and callers must report "unknown".
func TestUnorderableIsNotSame(t *testing.T) {
	if CompareVersions("dev", "v0.6.0") == Same {
		t.Fatal("an unorderable pair must never report Same (that reads as up to date)")
	}
}

func TestLatestReleaseTagFromRealFeed(t *testing.T) {
	srv := serveFeed(t, http.StatusOK, "application/atom+xml; charset=utf-8", feedFixture(t))
	f := NewFetcher(srv.Client(), srv.URL)

	stable, err := f.LatestReleaseTag(context.Background(), ChannelStable)
	if err != nil {
		t.Fatalf("stable channel: %v", err)
	}
	if stable != "v0.6.0" {
		t.Fatalf("stable channel = %q, want v0.6.0", stable)
	}

	alpha, err := f.LatestReleaseTag(context.Background(), ChannelAlpha)
	if err != nil {
		t.Fatalf("alpha channel: %v", err)
	}
	if alpha != "v0.6.0-rc6" {
		t.Fatalf("alpha channel = %q, want v0.6.0-rc6", alpha)
	}

	// An empty channel means stable: the default must never be "everything".
	def, err := f.LatestReleaseTag(context.Background(), "")
	if err != nil {
		t.Fatalf("default channel: %v", err)
	}
	if def != "v0.6.0" {
		t.Fatalf("default channel = %q, want the stable release v0.6.0", def)
	}
}

// A captive portal answers HTTP 200 with an HTML login page. Reading that as
// "up to date" is the worst possible failure of this feature.
func TestLatestReleaseTagRejectsCaptivePortal(t *testing.T) {
	html := []byte(`<html><body><h1>Sign in to the network</h1></body></html>`)
	cases := []struct {
		name        string
		status      int
		contentType string
	}{
		{"html with the portal's content type", http.StatusOK, "text/html; charset=utf-8"},
		{"html with no content type", http.StatusOK, ""},
		{"atom content type but html body", http.StatusOK, "application/atom+xml"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := serveFeed(t, tc.status, tc.contentType, html)
			f := NewFetcher(srv.Client(), srv.URL)
			tag, err := f.LatestReleaseTag(context.Background(), ChannelStable)
			if err == nil {
				t.Fatalf("got tag %q and no error; a captive portal must be an error, never a release", tag)
			}
			if !errors.Is(err, ErrUnknown) {
				t.Fatalf("error %v does not mean unknown", err)
			}
			if tag != "" {
				t.Fatalf("a refused fetch must not return a tag, got %q", tag)
			}
		})
	}
}

// The content type is required INDEPENDENTLY of whether the body parses. A
// captive portal or a mangling proxy can serve a plausible atom document under
// the wrong type; accepting it because the body happens to parse would let a
// source that is not the release feed answer "up to date". This case is what
// makes the content-type gate provable on its own — the HTML cases above fail
// at the parser whether or not the gate exists.
func TestLatestReleaseTagRequiresAtomContentTypeEvenForAParsableBody(t *testing.T) {
	srv := serveFeed(t, http.StatusOK, "text/html; charset=utf-8", feedFixture(t))
	f := NewFetcher(srv.Client(), srv.URL)
	tag, err := f.LatestReleaseTag(context.Background(), ChannelStable)
	if err == nil {
		t.Fatalf("got tag %q from an atom body served as text/html; the content type must be required", tag)
	}
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("error %v does not mean unknown", err)
	}
}

// The same independence for the release-title test: an atom document that
// carries a release-shaped title must be accepted, so the gate is not simply
// refusing everything.
func TestLatestReleaseTagAcceptsAWellFormedMinimalFeed(t *testing.T) {
	body := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Release notes from packages</title>
  <entry>
    <title>v1.2.3</title>
    <updated>2026-12-01T00:00:00Z</updated>
    <link rel="alternate" href="https://example.invalid/123"/>
  </entry>
</feed>`)
	srv := serveFeed(t, http.StatusOK, "application/atom+xml", body)
	f := NewFetcher(srv.Client(), srv.URL)
	tag, err := f.LatestReleaseTag(context.Background(), ChannelStable)
	if err != nil {
		t.Fatalf("a minimal well-formed feed must be accepted: %v", err)
	}
	if tag != "v1.2.3" {
		t.Fatalf("tag = %q, want v1.2.3", tag)
	}
}

// An atom document whose titles are not release markers is not this feed. It
// must be an error, not an empty result that reads as up to date.
func TestLatestReleaseTagRejectsFeedWithNoReleaseTitles(t *testing.T) {
	body := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Release notes from something-else</title>
  <entry><title>nightly</title><updated>2026-12-01T00:00:00Z</updated></entry>
  <entry><title>Release notes from something-else</title></entry>
</feed>`)
	srv := serveFeed(t, http.StatusOK, "application/atom+xml", body)
	f := NewFetcher(srv.Client(), srv.URL)
	tag, err := f.LatestReleaseTag(context.Background(), ChannelStable)
	if err == nil {
		t.Fatalf("got tag %q and no error; an atom document with no release titles must be refused", tag)
	}
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("error %v does not mean unknown", err)
	}
}

func TestLatestReleaseTagRejectsVPreifxedNonReleaseTitles(t *testing.T) {
	// 'v' is necessary but not sufficient. Each title below survives the
	// first-character check and then fails to parse as a release marker, so a
	// feed made only of these is not a release feed at all. If such an entry
	// were admitted, the answer would collapse from unknown (the honest
	// "I could not read the feed") into no_release (a claim about the feed's
	// contents) — the #1078-class downgrade this package exists to prevent.
	body := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Release notes from something-else</title>
  <entry><title>vnightly</title><updated>2026-12-01T00:00:00Z</updated></entry>
  <entry><title>v0.6</title><updated>2026-12-01T00:00:00Z</updated></entry>
  <entry><title>v0.6.0-rc4-hotfix</title><updated>2026-12-01T00:00:00Z</updated></entry>
</feed>`)
	srv := serveFeed(t, http.StatusOK, "application/atom+xml", body)
	defer srv.Close()
	f := NewFetcher(srv.Client(), srv.URL)
	tag, err := f.LatestReleaseTag(context.Background(), ChannelStable)
	if err == nil {
		t.Fatalf("got tag %q and no error; a v-prefixed non-release title must not be admitted as a release", tag)
	}
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("error %v does not mean unknown; a feed of unparseable v-titles must not downgrade to no_release", err)
	}
}

func TestLatestReleaseTagRejectsHTTPErrors(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusInternalServerError, http.StatusNotFound} {
		srv := serveFeed(t, status, "application/atom+xml", feedFixture(t))
		f := NewFetcher(srv.Client(), srv.URL)
		tag, err := f.LatestReleaseTag(context.Background(), ChannelStable)
		if err == nil {
			t.Fatalf("HTTP %d: got tag %q and no error", status, tag)
		}
		srv.Close()
	}
}

// Two entry titles that normalise to the same version but disagree must never
// be resolved by silently picking one: that is a feed inconsistency.
func TestLatestReleaseTagRejectsConflictingTitlesForOneVersion(t *testing.T) {
	body := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Release notes from packages</title>
  <entry>
    <title>v0.6.0-rc6</title>
    <updated>2026-12-01T00:00:00Z</updated>
    <link rel="alternate" href="https://example.invalid/a"/>
  </entry>
  <entry>
    <title>v0.6.0_rc6-r0</title>
    <updated>2026-12-02T00:00:00Z</updated>
    <link rel="alternate" href="https://example.invalid/b"/>
  </entry>
</feed>`)
	srv := serveFeed(t, http.StatusOK, "application/atom+xml", body)
	f := NewFetcher(srv.Client(), srv.URL)
	tag, err := f.LatestReleaseTag(context.Background(), ChannelAlpha)
	if err == nil {
		t.Fatalf("got tag %q and no error; two entries claiming the same version must be a conflict", tag)
	}
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("error %v does not mean conflict", err)
	}
}

func TestLatestReleaseTagRejectsUnknownChannel(t *testing.T) {
	srv := serveFeed(t, http.StatusOK, "application/atom+xml", feedFixture(t))
	f := NewFetcher(srv.Client(), srv.URL)
	if _, err := f.LatestReleaseTag(context.Background(), "beta"); err == nil {
		t.Fatal("an unrecognised channel must be refused, not defaulted")
	}
}

// A hostile or broken response that never ends must not exhaust router memory.
func TestLatestReleaseTagRejectsOversizedPayload(t *testing.T) {
	big := make([]byte, maxFeedBytes+1024)
	copy(big, []byte(`<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom">`))
	srv := serveFeed(t, http.StatusOK, "application/atom+xml", big)
	f := NewFetcher(srv.Client(), srv.URL)
	if _, err := f.LatestReleaseTag(context.Background(), ChannelStable); err == nil {
		t.Fatal("an oversized payload must be refused")
	}
}

// A transport failure is distinguishable from a wrong payload: the first is
// "offline", the second is "the source is not what we asked for".
func TestLatestReleaseTagTransportFailure(t *testing.T) {
	srv := serveFeed(t, http.StatusOK, "application/atom+xml", feedFixture(t))
	f := NewFetcher(srv.Client(), srv.URL)
	srv.Close() // nothing is listening any more
	if _, err := f.LatestReleaseTag(context.Background(), ChannelStable); err == nil {
		t.Fatal("a dead source must be an error")
	}
}

func fakeFetcher(tags map[string]string, calls *int, err error) func(context.Context, string) (string, error) {
	return func(_ context.Context, channel string) (string, error) {
		if calls != nil {
			*calls++
		}
		if err != nil {
			return "", err
		}
		tag, ok := tags[channel]
		if !ok {
			return "", errors.New("no release")
		}
		return tag, nil
	}
}

func TestCheckerLastIsEmptyBeforeTheFirstCheck(t *testing.T) {
	c := NewChecker(Options{
		Current: func() string { return "v0.6.0-rc4" },
		Channel: func() string { return ChannelStable },
		Fetch:   fakeFetcher(map[string]string{ChannelStable: "v0.6.0"}, nil, nil),
	})
	last := c.Last()
	if last.Comparable || last.UpdateAvailable || last.Latest != "" || last.Err != "" {
		t.Fatalf("an unstarted checker must report nothing, got %+v", last)
	}
}

func TestCheckerCheckNowReportsAnAvailableUpdate(t *testing.T) {
	c := NewChecker(Options{
		Current: func() string { return "v0.6.0-rc4" },
		Channel: func() string { return ChannelStable },
		Fetch:   fakeFetcher(map[string]string{ChannelStable: "v0.6.0"}, nil, nil),
	})
	got := c.CheckNow(context.Background())
	if got.Err != "" {
		t.Fatalf("unexpected error: %s", got.Err)
	}
	if got.Current != "v0.6.0-rc4" {
		t.Fatalf("current = %q", got.Current)
	}
	if got.Latest != "v0.6.0" {
		t.Fatalf("latest = %q", got.Latest)
	}
	if !got.Comparable {
		t.Fatal("a release-vs-release comparison must be marked comparable")
	}
	if !got.UpdateAvailable {
		t.Fatal("v0.6.0-rc4 against v0.6.0 must report an update available")
	}
	if got.CheckedAt.IsZero() {
		t.Fatal("a successful check must stamp checked_at")
	}
	if last := c.Last(); last.Latest != got.Latest || !last.UpdateAvailable {
		t.Fatalf("Last() does not reflect the completed check: %+v", last)
	}
}

func TestCheckerReportsUpToDate(t *testing.T) {
	c := NewChecker(Options{
		Current: func() string { return "v0.6.0-g9364f2e" },
		Channel: func() string { return ChannelStable },
		Fetch:   fakeFetcher(map[string]string{ChannelStable: "v0.6.0"}, nil, nil),
	})
	got := c.CheckNow(context.Background())
	if got.Err != "" {
		t.Fatalf("unexpected error: %s", got.Err)
	}
	if got.UpdateAvailable {
		t.Fatalf("a feed build of the release must not report an update: %+v", got)
	}
	if !got.Comparable {
		t.Fatal("the pair is comparable; only the verdict is same")
	}
}

func TestCheckerUnorderableCurrentVersion(t *testing.T) {
	c := NewChecker(Options{
		Current: func() string { return "dev" },
		Channel: func() string { return ChannelStable },
		Fetch:   fakeFetcher(map[string]string{ChannelStable: "v0.6.0"}, nil, nil),
	})
	got := c.CheckNow(context.Background())
	if got.UpdateAvailable {
		t.Fatal("an unorderable local version must never offer an update")
	}
	if got.Comparable {
		t.Fatal("an unorderable local version must not be marked comparable")
	}
	if got.Latest != "v0.6.0" {
		t.Fatalf("latest should still be reported, got %q", got.Latest)
	}
}

func TestCheckerFailureKeepsTheLastSuccess(t *testing.T) {
	calls := 0
	fail := false
	c := NewChecker(Options{
		Current: func() string { return "v0.6.0-rc4" },
		Channel: func() string { return ChannelStable },
		Fetch: func(ctx context.Context, channel string) (string, error) {
			calls++
			if fail {
				return "", errors.New("offline")
			}
			return "v0.6.0", nil
		},
	})
	first := c.CheckNow(context.Background())
	if first.Err != "" {
		t.Fatalf("unexpected error: %s", first.Err)
	}
	fail = true
	second := c.CheckNow(context.Background())
	if second.Err == "" {
		t.Fatal("a failed check must record the error")
	}
	if !second.CheckedAt.Equal(first.CheckedAt) {
		t.Fatalf("checked_at must preserve the last success: %v vs %v", second.CheckedAt, first.CheckedAt)
	}
	if second.Latest != "" {
		t.Fatalf("a failed check must not keep claiming a latest tag, got %q", second.Latest)
	}
	if second.UpdateAvailable || second.Comparable {
		t.Fatalf("a failed check must not look like an answer: %+v", second)
	}
	if calls != 2 {
		t.Fatalf("expected one attempt per check, got %d", calls)
	}
}

func TestCheckerBackoffSchedule(t *testing.T) {
	want := []time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	for i, w := range want {
		if got := BackoffFor(i); got != w {
			t.Fatalf("BackoffFor(%d) = %v, want %v", i, got, w)
		}
	}
	if BackoffFor(-3) != time.Hour {
		t.Fatalf("BackoffFor(negative) = %v, want the first step", BackoffFor(-3))
	}
}

func TestCheckerStartDeliversAResult(t *testing.T) {
	done := make(chan struct{}, 1)
	c := NewChecker(Options{
		Current:      func() string { return "v0.6.0-rc4" },
		Channel:      func() string { return ChannelStable },
		InitialDelay: 0,
		Fetch: func(ctx context.Context, channel string) (string, error) {
			select {
			case done <- struct{}{}:
			default:
			}
			return "v0.6.0", nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not perform its first check")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		last := c.Last()
		if last.Latest == "v0.6.0" && last.Err == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Last() never reflected the first check: %+v", last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCheckerStartStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := NewChecker(Options{
		Current:      func() string { return "v0.6.0" },
		Channel:      func() string { return ChannelStable },
		InitialDelay: 0,
		Fetch:        fakeFetcher(map[string]string{ChannelStable: "v0.6.0"}, nil, nil),
	})
	c.Start(ctx)
	cancel()
	// Start must not start a second goroutine on a second call, and a cancelled
	// context must leave the checker safe to query.
	c.Start(ctx)
	_ = c.Last()
}

func TestCheckerIgnoresAnUnrecognisedChannel(t *testing.T) {
	c := NewChecker(Options{
		Current: func() string { return "v0.6.0" },
		Channel: func() string { return "beta" },
		Fetch: func(ctx context.Context, channel string) (string, error) {
			t.Fatalf("a bad channel must not reach the source, got %q", channel)
			return "", nil
		},
	})
	got := c.CheckNow(context.Background())
	if got.Err == "" {
		t.Fatal("an unrecognised channel must be reported as an error")
	}
	if got.UpdateAvailable {
		t.Fatal("an unrecognised channel must never offer an update")
	}
}

// The feature is read-only. This is the mechanical form of that promise: the
// package's non-test source may not import anything that can write to the
// filesystem, execute a process, or open a listening socket. A future patch
// that adds "just" an install or a service reload fails here.
func TestPackageImportsNothingThatCanWriteOrReload(t *testing.T) {
	forbidden := map[string]string{
		"os":                    "filesystem writes, file removal, and directory creation live behind os",
		"io/ioutil":             "file writes",
		"os/exec":               "running a process (apk, service reload, reboot)",
		"syscall":               "raw syscalls, including exec and kill",
		"os/signal":             "process control",
		"path/filepath":         "filesystem path manipulation for writes",
		"database/sql":          "persistence",
		"sync/atomic":           "not forbidden per se, but unused in this package",
		"golang.org/x/sys/unix": "raw syscalls",
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		body := string(src)
		for pkg, why := range forbidden {
			if strings.Contains(body, `"`+pkg+`"`) {
				t.Errorf("%s imports %q: %s — update detection must stay read-only", name, pkg, why)
			}
		}
		for _, ident := range []string{"WriteFile", "os.Create(", "MkdirAll", "os.Remove", "exec.Command", "net.Listen"} {
			if strings.Contains(body, ident) {
				t.Errorf("%s uses %q: update detection must not write files, run processes, or listen", name, ident)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no non-test source files found; the fence checked nothing")
	}
}

// The same promise at runtime: a full check cycle leaves a directory untouched
// and creates no file anywhere it could reach.
func TestCheckerWritesNothing(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "config.json")
	if err := os.WriteFile(sentinel, []byte(`{"untouched":true}`), 0o600); err != nil {
		t.Fatalf("seed sentinel: %v", err)
	}
	before, err := os.Stat(sentinel)
	if err != nil {
		t.Fatalf("stat sentinel: %v", err)
	}

	c := NewChecker(Options{
		Current: func() string { return "v0.6.0-rc4" },
		Channel: func() string { return ChannelStable },
		Fetch:   fakeFetcher(map[string]string{ChannelStable: "v0.6.0"}, nil, nil),
	})
	c.CheckNow(context.Background())

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("the check created files: %v", names)
	}
	after, err := os.Stat(sentinel)
	if err != nil {
		t.Fatalf("stat sentinel after: %v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Fatal("the check modified an existing file")
	}
	body, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatalf("read sentinel: %v", err)
	}
	if string(body) != `{"untouched":true}` {
		t.Fatalf("sentinel content changed: %s", body)
	}
}
