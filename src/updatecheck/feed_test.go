package updatecheck

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseReleasesFrozenFixture(t *testing.T) {
	f, err := os.Open("testdata/packages-releases.atom")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	rels, err := ParseReleases(f)
	if err != nil {
		t.Fatalf("frozen feed must parse: %v", err)
	}
	if len(rels) != 2 {
		t.Fatalf("frozen feed has 2 entries, parsed %d", len(rels))
	}
	got := map[string]Release{}
	for _, r := range rels {
		got[r.Version] = r
	}
	for _, want := range []string{"v0.6.0", "v0.6.0-rc6"} {
		if _, ok := got[want]; !ok {
			t.Fatalf("frozen feed must carry %s, parsed %v", want, got)
		}
	}
	if got["v0.6.0"].Link == "" {
		t.Fatal("a release must carry the entry link; the board shows it")
	}
	if got["v0.6.0"].Published.IsZero() {
		t.Fatal("a release must carry its published time")
	}
}

func TestParseReleasesRejectsPayloadWithoutVersions(t *testing.T) {
	// A captive portal answering HTTP 200 with a login page is the failure
	// mode this whole feature exists to not report as "up to date".
	html := `<!doctype html><html><body><h1>Please sign in</h1></body></html>`
	if _, err := ParseReleases(strings.NewReader(html)); err == nil {
		t.Fatal("HTML must not parse as a release feed")
	}
	empty := `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom"><title>empty</title></feed>`
	if _, err := ParseReleases(strings.NewReader(empty)); err == nil {
		t.Fatal("an atom feed with no version-titled entry must be refused, not treated as no release")
	}
	garbageTitles := `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom">
	  <entry><title>nightly</title><link rel="alternate" href="https://example.invalid/x"/></entry>
	</feed>`
	if _, err := ParseReleases(strings.NewReader(garbageTitles)); err == nil {
		t.Fatal("entries whose titles are not vX.Y.Z must be refused")
	}
}

func TestSelectLatestByChannel(t *testing.T) {
	feed := `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom">
	  <entry><title>v0.6.0</title><updated>2026-10-21T02:06:45Z</updated><link rel="alternate" href="https://example.invalid/v0.6.0"/></entry>
	  <entry><title>v0.6.1-rc2</title><updated>2026-11-01T00:00:00Z</updated><link rel="alternate" href="https://example.invalid/v0.6.1-rc2"/></entry>
	  <entry><title>v0.5.9</title><updated>2026-09-01T00:00:00Z</updated><link rel="alternate" href="https://example.invalid/v0.5.9"/></entry>
	</feed>`
	rels, err := ParseReleases(strings.NewReader(feed))
	if err != nil {
		t.Fatal(err)
	}

	stable, err := SelectLatest(rels, ChannelStable)
	if err != nil {
		t.Fatalf("stable channel must select a release: %v", err)
	}
	if stable.Version != "v0.6.0" {
		t.Fatalf("stable must ignore pre-releases: got %s, want v0.6.0", stable.Version)
	}

	alpha, err := SelectLatest(rels, ChannelAlpha)
	if err != nil {
		t.Fatalf("alpha channel must select a release: %v", err)
	}
	if alpha.Version != "v0.6.1-rc2" {
		t.Fatalf("alpha must include pre-releases: got %s, want v0.6.1-rc2", alpha.Version)
	}
}

func TestSelectLatestNoReleaseForChannel(t *testing.T) {
	feed := `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom">
	  <entry><title>v0.6.1-rc2</title><link rel="alternate" href="https://example.invalid/v0.6.1-rc2"/></entry>
	</feed>`
	rels, err := ParseReleases(strings.NewReader(feed))
	if err != nil {
		t.Fatal(err)
	}
	_, err = SelectLatest(rels, ChannelStable)
	var fe *FetchError
	if !errors.As(err, &fe) || fe.Kind != FetchNoRelease {
		t.Fatalf("a stable channel with only pre-releases must be no_release, got %v", err)
	}
}

func TestSelectLatestConflict(t *testing.T) {
	// Two entries claim the same version but point at different release pages.
	// Guessing which is authoritative would be exactly the silent-wrong-answer
	// class this package must not produce.
	feed := `<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom">
	  <entry><title>v0.6.0</title><link rel="alternate" href="https://example.invalid/a"/></entry>
	  <entry><title>v0.6.0-g9364f2e</title><link rel="alternate" href="https://example.invalid/b"/></entry>
	</feed>`
	rels, err := ParseReleases(strings.NewReader(feed))
	if err != nil {
		t.Fatal(err)
	}
	_, err = SelectLatest(rels, ChannelStable)
	var fe *FetchError
	if !errors.As(err, &fe) || fe.Kind != FetchConflict {
		t.Fatalf("duplicate version with different links must be a conflict, got %v", err)
	}
}

func TestFetcherContentTypeGate(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Method != http.MethodGet {
			t.Errorf("feed fetch must be a GET, got %s", r.Method)
		}
		// A captive portal: HTTP 200, HTML body, plausible login page.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><body>Login required</body></html>`))
	}))
	defer srv.Close()

	f := NewFetcher(srv.Client())
	f.URL = srv.URL
	_, err := f.Fetch(context.Background(), ChannelStable)
	var fe *FetchError
	if !errors.As(err, &fe) || fe.Kind != FetchUnexpected {
		t.Fatalf("text/html 200 must be %s, got %v", FetchUnexpected, err)
	}
	if !strings.Contains(fe.Reason, "content-type") {
		t.Fatalf("the refusal must name the content type, got %q", fe.Reason)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("exactly one GET per check, got %d", got)
	}
}

func TestFetcherOfflineIsNotUpToDate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing is listening: transport failure

	f := NewFetcher(&http.Client{Timeout: 2 * time.Second})
	f.URL = url
	_, err := f.Fetch(context.Background(), ChannelStable)
	var fe *FetchError
	if !errors.As(err, &fe) || fe.Kind != FetchOffline {
		t.Fatalf("an unreachable source must be %s, got %v", FetchOffline, err)
	}
}

func TestFetcherRejectsOversizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		big := strings.Repeat("x", maxFeedBytes+1)
		_, _ = w.Write([]byte(big))
	}))
	defer srv.Close()

	f := NewFetcher(srv.Client())
	f.URL = srv.URL
	if _, err := f.Fetch(context.Background(), ChannelStable); err == nil {
		t.Fatal("an oversized body must be refused rather than buffered")
	}
}

func TestFetcherAcceptsContentTypeWithParameters(t *testing.T) {
	body, err := os.ReadFile("testdata/packages-releases.atom")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	f := NewFetcher(srv.Client())
	f.URL = srv.URL
	rel, err := f.Fetch(context.Background(), ChannelStable)
	if err != nil {
		t.Fatalf("live-shaped response must parse: %v", err)
	}
	if rel.Version != "v0.6.0" {
		t.Fatalf("got %s, want v0.6.0", rel.Version)
	}
}
