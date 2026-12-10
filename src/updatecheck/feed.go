package updatecheck

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxFeedBytes bounds what one check can buffer. The live feed is 3.8 KB; a
// captive portal that answers with a video, or a hostile response that never
// ends, must not be able to exhaust a router's memory.
const maxFeedBytes = 1 << 20 // 1 MiB

// Feed content type. A captive portal answers HTTP 200 with an HTML login
// page, so the status code alone is not evidence.
const atomContentType = "application/atom+xml"

// Release is one version-titled entry of the feed.
type Release struct {
	Version   string
	Link      string
	Published time.Time
}

// FetchErrorKind classifies why a fetch did not produce a release. The
// distinction matters to the caller because it maps onto the reported state:
// a transport failure is `offline`, an unparseable or wrongly-typed payload is
// `unknown`, and an empty channel is `no_release`. None of them may ever be
// reported as `up_to_date`.
type FetchErrorKind string

const (
	FetchOffline    FetchErrorKind = "offline"
	FetchUnexpected FetchErrorKind = "unexpected"
	FetchNoRelease  FetchErrorKind = "no_release"
	FetchConflict   FetchErrorKind = "conflict"
)

type FetchError struct {
	Kind   FetchErrorKind
	Reason string
}

func (e *FetchError) Error() string {
	if e.Reason == "" {
		return string(e.Kind)
	}
	return string(e.Kind) + ": " + e.Reason
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	Title   string     `xml:"title"`
	Updated string     `xml:"updated"`
	Links   []atomLink `xml:"link"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
	Href string `xml:"href,attr"`
}

// ParseReleases extracts version-titled entries from an atom feed.
//
// At least one entry title must be a release marker (vX.Y.Z…). An HTML login
// page, an empty feed, or a feed whose titles are "nightly" is REFUSED rather
// than treated as "no release": the difference between "the source is not what
// we asked for" and "the channel is empty" is the difference between a bug and
// a fact.
func ParseReleases(r io.Reader) ([]Release, error) {
	var feed atomFeed
	dec := xml.NewDecoder(r)
	dec.Strict = false
	if err := dec.Decode(&feed); err != nil {
		return nil, fmt.Errorf("payload is not an atom feed: %w", err)
	}
	var out []Release
	for _, e := range feed.Entries {
		title := strings.TrimSpace(e.Title)
		if !strings.HasPrefix(title, "v") {
			continue
		}
		if _, ok := ParseVersion(title); !ok {
			continue
		}
		rel := Release{Version: title, Link: entryLink(e.Links)}
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(e.Updated)); err == nil {
			rel.Published = t
		}
		out = append(out, rel)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no entry title matched ^v<major>.<minor>.<patch>: not the expected release feed")
	}
	return out, nil
}

func entryLink(links []atomLink) string {
	for _, l := range links {
		if l.Rel == "alternate" && l.Href != "" {
			return l.Href
		}
	}
	for _, l := range links {
		if l.Href != "" {
			return l.Href
		}
	}
	return ""
}

// SelectLatest picks the newest release the channel may track.
//
//   - stable tracks plain releases only: a pre-release is never offered to a
//     router that asked for stable, even when it is numerically newer.
//   - alpha tracks everything published, including pre-releases.
//
// A version that appears twice with different release links is a conflict. It
// is not resolved by guessing: two different pages for one version means the
// feed is inconsistent and the honest answer is `conflict`.
func SelectLatest(releases []Release, channel string) (Release, error) {
	if channel != ChannelStable && channel != ChannelAlpha {
		return Release{}, &FetchError{Kind: FetchUnexpected, Reason: fmt.Sprintf("unrecognised channel %q", channel)}
	}

	var best *Release
	var bestKey VersionKey
	for i := range releases {
		key, ok := ParseVersion(releases[i].Version)
		if !ok {
			continue
		}
		if channel == ChannelStable && key.Rank != rankRelease {
			continue
		}
		if best == nil || key.greaterThan(bestKey) {
			best = &releases[i]
			bestKey = key
		}
	}
	if best == nil {
		return Release{}, &FetchError{Kind: FetchNoRelease, Reason: fmt.Sprintf("no release published on channel %s", channel)}
	}
	for i := range releases {
		key, ok := ParseVersion(releases[i].Version)
		if !ok {
			continue
		}
		if key != bestKey {
			continue
		}
		if releases[i].Link != best.Link {
			return Release{}, &FetchError{
				Kind:   FetchConflict,
				Reason: fmt.Sprintf("two entries claim %s with different links (%s vs %s)", best.Version, best.Link, releases[i].Link),
			}
		}
	}
	return *best, nil
}

// Fetcher performs exactly one GET per call.
type Fetcher struct {
	Client *http.Client
	URL    string
}

func NewFetcher(client *http.Client) *Fetcher {
	if client == nil {
		// One client, one timeout. No retry loop here: retry pacing belongs to
		// the checker, so an offline router makes one attempt per step.
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &Fetcher{Client: client, URL: FeedURL}
}

// Fetch reads the feed once and returns the newest release the channel may
// track. Every failure path returns a *FetchError carrying the class.
func (f *Fetcher) Fetch(ctx context.Context, channel string) (Release, error) {
	u, err := url.Parse(f.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return Release{}, &FetchError{Kind: FetchUnexpected, Reason: fmt.Sprintf("refusing feed URL %q", f.URL)}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return Release{}, &FetchError{Kind: FetchUnexpected, Reason: err.Error()}
	}
	// The atom representation, not the HTML release page: a CDN that
	// negotiates on Accept gives us the machine-readable form or a refusal.
	req.Header.Set("Accept", atomContentType)

	resp, err := f.Client.Do(req)
	if err != nil {
		return Release{}, &FetchError{Kind: FetchOffline, Reason: err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Release{}, &FetchError{
			Kind:   FetchUnexpected,
			Reason: fmt.Sprintf("source answered HTTP %d", resp.StatusCode),
		}
	}

	mediaType := resp.Header.Get("Content-Type")
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = mediaType[:i]
	}
	if !strings.EqualFold(strings.TrimSpace(mediaType), atomContentType) {
		return Release{}, &FetchError{
			Kind:   FetchUnexpected,
			Reason: fmt.Sprintf("content-type %q is not %s — refusing (a captive portal answers 200 with HTML)", mediaType, atomContentType),
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return Release{}, &FetchError{Kind: FetchOffline, Reason: err.Error()}
	}
	if len(body) > maxFeedBytes {
		return Release{}, &FetchError{Kind: FetchUnexpected, Reason: fmt.Sprintf("payload exceeds %d bytes", maxFeedBytes)}
	}

	releases, err := ParseReleases(strings.NewReader(string(body)))
	if err != nil {
		return Release{}, &FetchError{Kind: FetchUnexpected, Reason: err.Error()}
	}
	return SelectLatest(releases, channel)
}
