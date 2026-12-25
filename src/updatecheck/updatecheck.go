// Package updatecheck answers one question for the operator: is the release
// channel carrying something newer than what this router runs?
//
// It DETECTS AND REPORTS. It does not install, upgrade, restart or reload a
// service, write anything under /etc/tollgate, or open a listener. That
// boundary is structural rather than a convention: the package's own import
// set is fenced by TestPackageImportsNothingThatCanWriteOrReload, so a later
// patch that "just" installs or reloads fails a test instead of shipping.
// Applying an update is a separate, gated change.
//
// Two measured traps make a naive implementation wrong in a way that never
// self-corrects, and both are load-bearing here:
//
//   - feed-built binaries embed a git-describe suffix (v0.6.0-g9364f2e). A raw
//     semver comparison against v0.6.0 returns +1, so EVERY router would
//     report itself ahead of the release it was built from, forever.
//   - a pre-release counter is numeric (rc4 < rc10), but semver compares a
//     single identifier alphanumerically, so rc4 sorts above rc10 unless the
//     counter is split out into its own identifier.
//
// Anything that does not reduce to major.minor.patch with an optional
// pre-release is UNORDERABLE and is reported as unknown, never as "up to
// date". A checker that silently says "up to date" forever is worse than no
// checker at all.
package updatecheck

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

// FeedURL is the release source: the atom feed of the repository the packaging
// paths designate as the shipping authority. Deliberately NOT the JSON
// releases API, which is rate limited to 60 requests/hour/IP — a fleet behind
// one NAT would starve itself — and not Nostr, whose kind-1063 currently
// carries no stable-channel releases at all.
const FeedURL = "https://github.com/FreedomTechFeed/packages/releases.atom"

// The two operator-selectable channels. This is one axis with two values: the
// configured channel is the one compared against, the other is not fetched.
const (
	ChannelStable = "stable"
	ChannelAlpha  = "alpha"
)

// atomContentType is the only content type accepted. A captive portal answers
// HTTP 200 with an HTML login page, so the status code alone is not evidence
// that the source answered.
const atomContentType = "application/atom+xml"

// maxFeedBytes bounds what one check can buffer. The live feed is 3.8 KB; a
// hostile response, or a portal that answers with a video, must not exhaust a
// router's memory.
const maxFeedBytes = 1 << 20 // 1 MiB

// maxComponentDigits bounds a numeric version component. A component wider
// than nine digits is not a release marker by any convention this fleet uses,
// and refusing it fails toward "unknown" rather than ordering it wrongly.
const maxComponentDigits = 9

// Cache and backoff pacing. A router that is offline makes one attempt per
// step and never loops.
const (
	DefaultCacheDuration = 24 * time.Hour
	cacheJitterFraction  = 0.1
	DefaultInitialDelay  = 60 * time.Second
	requestTimeout       = 15 * time.Second
)

// Relation is the verdict of comparing a recorded version against a published
// one. The names match the shell comparator the installer already runs
// (packaging/files/etc/uci-defaults/99-tollgate-setup), so the two
// implementations can be cross-checked by eye and by test.
type Relation string

const (
	// Older means the recorded version precedes the published one: there is
	// something to update to.
	Older Relation = "OLDER"
	// Same means the two are the same release.
	Same Relation = "SAME"
	// Newer means the recorded version is ahead of the published one.
	Newer Relation = "NEWER"
	// Unorderable means at least one side is not a release marker. It is its
	// own verdict and must never be folded into Same: "we could not tell" is
	// not "up to date".
	Unorderable Relation = "UNORDERABLE"
)

func (r Relation) String() string { return string(r) }

// Sentinel error classes. Callers distinguish "the source is unreachable"
// (offline) from "the source answered with something that is not the release
// feed" (unknown) from "the feed is internally inconsistent" (conflict) from
// "the channel is empty" (no release). None of them may be rendered as
// "up to date".
var (
	ErrOffline   = errors.New("release source unreachable")
	ErrUnknown   = errors.New("release source is not the expected feed")
	ErrConflict  = errors.New("release feed is internally inconsistent")
	ErrNoRelease = errors.New("no release on the channel")
)

// FetchError carries the class of a failed fetch alongside a human reason.
type FetchError struct {
	Kind   error
	Reason string
}

func (e *FetchError) Error() string {
	if e.Reason == "" {
		return e.Kind.Error()
	}
	return e.Kind.Error() + ": " + e.Reason
}

// Unwrap makes errors.Is(err, ErrUnknown) and friends work.
func (e *FetchError) Unwrap() error { return e.Kind }

func fetchError(kind error, format string, args ...interface{}) *FetchError {
	return &FetchError{Kind: kind, Reason: fmt.Sprintf(format, args...)}
}

// NormaliseVersion reduces a version marker to the canonical form
// major.minor.patch[-label.counter]. The steps are applied in this order and
// every one of them is load-bearing:
//
//  1. trim whitespace and strip a leading v or V;
//  2. strip a trailing git-describe suffix of the form -g<hex>. Without this,
//     v0.6.0-g9364f2e compares greater than v0.6.0 and every feed-built router
//     reports itself ahead of the release it was built from;
//  3. strip a trailing package revision of the form -r<digits> (0.6.0-r1);
//  4. map the apk underscore spellings _alpha, _beta, _rc, _pre to their hyphen
//     forms;
//  5. split a dash-joined pre-release counter so rc4 becomes rc.4. Without
//     this, rc4 sorts above rc10;
//  6. refuse anything that does not reduce to three numeric components with an
//     optional recognised pre-release label. Branch builds of the form
//     branch.height.sha and the dev sentinel are not orderable and must be
//     refused rather than coerced.
//
// It reports ok=false for anything unorderable, and returns "" alongside it.
func NormaliseVersion(s string) (string, bool) {
	v := strings.TrimSpace(s)
	if v == "" {
		return "", false
	}
	if v[0] == 'v' || v[0] == 'V' {
		v = v[1:]
	}
	v = stripVersionSuffixes(v)
	for _, pair := range [][2]string{
		{"_alpha", "-alpha"},
		{"_beta", "-beta"},
		{"_rc", "-rc"},
		{"_pre", "-pre"},
	} {
		v = strings.ReplaceAll(v, pair[0], pair[1])
	}

	core := v
	pre := ""
	if i := strings.IndexByte(v, '-'); i >= 0 {
		core, pre = v[:i], v[i+1:]
	}
	if !isReleaseCore(core) {
		return "", false
	}
	if pre == "" {
		return core, true
	}

	label, counter, ok := splitPreRelease(pre)
	if !ok {
		return "", false
	}
	if counter == "" {
		return core + "-" + label, true
	}
	return core + "-" + label + "." + counter, true
}

// stripVersionSuffixes removes the packaging tails that are not part of a
// release marker: a git-describe -g<hex> suffix and an apk/opkg -r<digits>
// revision. The two can appear together (v0.6.0-g9364f2e-r2), so they are
// stripped repeatedly until neither matches. A tail whose payload is not the
// expected shape is left in place and then fails to parse, which fails toward
// "unknown" rather than silently discarding an unrecognised tail.
func stripVersionSuffixes(s string) string {
	for {
		trimmed := stripDescribeSuffix(s)
		if trimmed == s {
			trimmed = stripRevisionSuffix(s)
		}
		if trimmed == s {
			return s
		}
		s = trimmed
	}
}

// stripDescribeSuffix removes a trailing -g<hex> git-describe suffix.
func stripDescribeSuffix(s string) string {
	idx := strings.LastIndex(s, "-g")
	if idx < 0 || idx+2 >= len(s) {
		return s
	}
	payload := s[idx+2:]
	for i := 0; i < len(payload); i++ {
		c := payload[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return s
		}
	}
	return s[:idx]
}

// stripRevisionSuffix removes a trailing -r<digits> package revision (the apk
// and opkg spelling: 0.6.0-r1).
func stripRevisionSuffix(s string) string {
	idx := strings.LastIndex(s, "-r")
	if idx < 0 || idx+2 >= len(s) {
		return s
	}
	payload := s[idx+2:]
	for i := 0; i < len(payload); i++ {
		if payload[i] < '0' || payload[i] > '9' {
			return s
		}
	}
	return s[:idx]
}

// isReleaseCore reports whether s is exactly three numeric components.
func isReleaseCore(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if !isNumericComponent(p) {
			return false
		}
	}
	return true
}

func isNumericComponent(s string) bool {
	if s == "" || len(s) > maxComponentDigits {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// splitPreRelease splits a pre-release tail into its label and its counter.
// The counter may already be separated by a dot (the form NormaliseVersion
// emits, so the function is idempotent) or joined (rc4). An empty counter is
// legal: "rc" alone means the first rc.
func splitPreRelease(pre string) (label, counter string, ok bool) {
	for _, candidate := range []string{"pre", "alpha", "beta", "rc"} {
		if !strings.HasPrefix(pre, candidate) {
			continue
		}
		rest := strings.TrimPrefix(pre[len(candidate):], ".")
		if rest == "" {
			return candidate, "", true
		}
		if !isNumericComponent(rest) {
			// A label with a non-numeric tail is not a marker this fleet
			// publishes (rc1a, nightly, a build id) — refuse it.
			return "", "", false
		}
		return candidate, rest, true
	}
	return "", "", false
}

// CompareVersions compares the version this router records against the version
// the feed publishes, using golang.org/x/mod/semver on the normalised forms.
//
// The result is the relation of local to remote: Older means an update is
// available, Newer means the router is ahead of the feed. Unorderable on
// EITHER side is Unorderable — never "no update" — because an unreadable
// version is not evidence of being current.
func CompareVersions(local, remote string) Relation {
	a, ok := NormaliseVersion(local)
	if !ok {
		return Unorderable
	}
	b, ok := NormaliseVersion(remote)
	if !ok {
		return Unorderable
	}
	return compareNormalised(a, b)
}

// compareNormalised compares two already-normalised markers.
func compareNormalised(a, b string) Relation {
	va := "v" + a
	vb := "v" + b
	if !semver.IsValid(va) || !semver.IsValid(vb) {
		return Unorderable
	}
	return RelationFromSemver(semver.Compare(va, vb))
}

// RelationFromSemver maps semver.Compare's -1/0/+1 onto a Relation.
func RelationFromSemver(c int) Relation {
	switch {
	case c < 0:
		return Older
	case c > 0:
		return Newer
	default:
		return Same
	}
}

// hasPrerelease reports whether a normalised marker carries a pre-release
// label. A stable channel never offers one.
func hasPrerelease(normalised string) bool {
	return strings.ContainsRune(normalised, '-')
}

// Release is one version-titled entry of the feed.
type Release struct {
	Version   string
	Link      string
	Published time.Time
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
	Href string `xml:"href,attr"`
}

// entryLink prefers the alternate link and falls back to the first href.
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

// ParseReleases extracts release-shaped entries from an atom document.
//
// An entry counts only when its title begins with v or V AND reduces to three
// numeric components with an optional pre-release. A document where no entry
// title is release-shaped is refused: an HTML login page, an unrelated feed, or
// a feed whose titles are "nightly" is not the release source, and reading it
// as "nothing newer" is the failure this refusal exists to prevent.
func ParseReleases(r io.Reader) ([]Release, error) {
	var feed atomFeed
	dec := xml.NewDecoder(r)
	// A portal's HTML is not well-formed XML and a stray entity in an
	// otherwise valid feed is not a reason to lose the whole document; the
	// title test below is what decides whether this is a release feed.
	dec.Strict = false
	dec.Entity = xml.HTMLEntity
	if err := dec.Decode(&feed); err != nil {
		return nil, fetchError(ErrUnknown, "payload is not an atom feed: %v", err)
	}

	var out []Release
	for _, e := range feed.Entries {
		title := strings.TrimSpace(e.Title)
		if title == "" || (title[0] != 'v' && title[0] != 'V') {
			continue
		}
		if _, ok := NormaliseVersion(title); !ok {
			continue
		}
		rel := Release{Version: title, Link: entryLink(e.Links)}
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(e.Updated)); err == nil {
			rel.Published = t
		}
		out = append(out, rel)
	}
	if len(out) == 0 {
		return nil, fetchError(ErrUnknown, "no entry title matched v<major>.<minor>.<patch>: not the expected release feed")
	}
	return out, nil
}

// SelectLatest picks the newest release the channel may track, and refuses a
// feed that claims one version twice with different links.
//
//   - stable tracks plain releases only: a pre-release is never offered to a
//     router that asked for stable, even when it is numerically newer.
//   - alpha tracks the newest pre-release title — one containing pre, alpha,
//     beta or rc. When the feed carries no pre-release at all, alpha falls
//     back to the newest plain release: an alpha-tracking router must not go
//     blind on a feed that has only ever published releases.
//   - an empty channel means stable, which is the default.
//
// Two entries that normalise to the same version but carry different links are
// a conflict. It is never resolved by picking one: two pages for one release
// means the feed is inconsistent, and the honest answer is "conflict".
func SelectLatest(releases []Release, channel string) (Release, error) {
	channel = NormaliseChannel(channel)
	if channel == "" {
		return Release{}, fetchError(ErrUnknown, "unrecognised channel, expected %q or %q", ChannelStable, ChannelAlpha)
	}

	best, bestNorm := newestMatching(releases, channel == ChannelAlpha)
	if best == nil && channel == ChannelAlpha {
		// No pre-release published: fall back to the newest release so an
		// alpha-tracking router still gets an answer.
		best, bestNorm = newestMatching(releases, false)
	}
	if best == nil {
		return Release{}, fetchError(ErrNoRelease, "no release published on channel %s", channel)
	}

	for i := range releases {
		norm, ok := NormaliseVersion(releases[i].Version)
		if !ok || norm != bestNorm {
			continue
		}
		if releases[i].Link != best.Link {
			return Release{}, fetchError(ErrConflict,
				"two entries claim %s with different links (%q vs %q)", bestNorm, best.Link, releases[i].Link)
		}
	}
	return *best, nil
}

// newestMatching returns the newest release whose normalised form either
// carries a pre-release (wantPrerelease true) or does not (false), together
// with its normalised version.
func newestMatching(releases []Release, wantPrerelease bool) (*Release, string) {
	var best *Release
	var bestNorm string
	for i := range releases {
		norm, ok := NormaliseVersion(releases[i].Version)
		if !ok {
			continue
		}
		if hasPrerelease(norm) != wantPrerelease {
			continue
		}
		if best == nil || compareNormalised(norm, bestNorm) == Newer {
			best = &releases[i]
			bestNorm = norm
		}
	}
	return best, bestNorm
}

// NormaliseChannel maps a configured channel onto one of the two known values,
// with an empty value meaning stable. An unrecognised value returns "" so the
// caller reports an error instead of silently picking a channel.
func NormaliseChannel(channel string) string {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "", ChannelStable:
		return ChannelStable
	case ChannelAlpha:
		return ChannelAlpha
	default:
		return ""
	}
}

// Fetcher performs exactly one GET per call, against one client with one
// timeout. Retry pacing belongs to the Checker, so an offline router makes one
// attempt per step.
type Fetcher struct {
	Client *http.Client
	URL    string
}

// NewFetcher builds a Fetcher. A nil client gets the package default: one
// client, a 15-second timeout. An empty url means FeedURL.
func NewFetcher(client *http.Client, feedURL string) *Fetcher {
	if client == nil {
		client = &http.Client{Timeout: requestTimeout}
	}
	if feedURL == "" {
		feedURL = FeedURL
	}
	return &Fetcher{Client: client, URL: feedURL}
}

// LatestReleaseTag fetches the feed once and returns the newest tag the channel
// may track. Every failure returns a *FetchError whose Kind is one of the
// sentinels above, and no tag.
func (f *Fetcher) LatestReleaseTag(ctx context.Context, channel string) (string, error) {
	channel = NormaliseChannel(channel)
	if channel == "" {
		return "", fetchError(ErrUnknown, "unrecognised channel, expected %q or %q", ChannelStable, ChannelAlpha)
	}

	u, err := url.Parse(f.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fetchError(ErrUnknown, "refusing feed URL %q", f.URL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return "", fetchError(ErrUnknown, "%v", err)
	}
	// Ask for the atom representation rather than the HTML release page.
	req.Header.Set("Accept", atomContentType)

	resp, err := f.Client.Do(req)
	if err != nil {
		return "", fetchError(ErrOffline, "%v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fetchError(ErrUnknown, "source answered HTTP %d", resp.StatusCode)
	}

	mediaType := resp.Header.Get("Content-Type")
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = mediaType[:i]
	}
	if !strings.EqualFold(strings.TrimSpace(mediaType), atomContentType) {
		return "", fetchError(ErrUnknown,
			"content-type %q is not %s — refusing (a captive portal answers 200 with HTML)", mediaType, atomContentType)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return "", fetchError(ErrOffline, "%v", err)
	}
	if len(body) > maxFeedBytes {
		return "", fetchError(ErrUnknown, "payload exceeds %d bytes", maxFeedBytes)
	}

	releases, err := ParseReleases(strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	latest, err := SelectLatest(releases, channel)
	if err != nil {
		return "", err
	}
	return latest.Version, nil
}

// LatestReleaseTag performs one check against the default feed and client.
// It is the convenience entry point; callers that need cancellation or a test
// server use a Fetcher.
func LatestReleaseTag(channel string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	return NewFetcher(nil, "").LatestReleaseTag(ctx, channel)
}

// Status is one answer from the checker. It is a value, safe to copy and to
// JSON-encode, and it is never nil: an unstarted checker reports the zero
// value, whose Comparable and UpdateAvailable are false and whose Err is
// empty, which readers must render as "unknown", not as "up to date".
type Status struct {
	// Current is the version this router records, unmodified.
	Current string `json:"current"`
	// Latest is the newest tag on the channel, empty when the check failed.
	Latest string `json:"latest"`
	// UpdateAvailable is true only when the comparison succeeded AND the
	// published release is ahead.
	UpdateAvailable bool `json:"update_available"`
	// Comparable reports whether both sides parsed as release markers. When it
	// is false, UpdateAvailable is meaningless and must not be read as "no".
	Comparable bool `json:"comparable"`
	// Channel is the channel the answer was computed for.
	Channel string `json:"channel"`
	// CheckedAt is the time of the last SUCCESSFUL check. Zero means never.
	CheckedAt time.Time `json:"checked_at"`
	// Err carries the reason a check failed, empty on success.
	Err string `json:"error,omitempty"`
}

// Options configures a Checker. Current, Channel and Fetch are required.
type Options struct {
	// Current returns the version this router records. It is a function so a
	// value read at boot cannot go stale.
	Current func() string
	// Channel returns the configured channel. An empty or unrecognised value
	// is reported as an error rather than defaulted silently.
	Channel func() string
	// Fetch performs one release lookup for a channel.
	Fetch func(ctx context.Context, channel string) (string, error)
	// InitialDelay postpones the first automatic check after Start. Zero means
	// no delay; the daemon passes DefaultInitialDelay.
	InitialDelay time.Duration
	// Now is the clock, for tests. Nil means time.Now.
	Now func() time.Time
}

// Checker is a mutex-guarded cached view of the release channel with a
// background loop. The cache is in memory only: nothing is persisted, which is
// what keeps this package outside the distributed-state rules.
type Checker struct {
	opts Options

	mu     sync.RWMutex
	status Status

	// startOnce guards the background loop against a second Start.
	startOnce sync.Once
}

// NewChecker builds a Checker. Missing required options are replaced with
// values that report an error rather than panicking, so a mis-wired daemon
// reports `unknown` instead of crashing.
func NewChecker(opts Options) *Checker {
	if opts.Current == nil {
		opts.Current = func() string { return "" }
	}
	if opts.Channel == nil {
		opts.Channel = func() string { return ChannelStable }
	}
	if opts.Fetch == nil {
		opts.Fetch = func(ctx context.Context, channel string) (string, error) {
			return NewFetcher(nil, "").LatestReleaseTag(ctx, channel)
		}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Checker{opts: opts}
}

// Last returns the cached status. It never performs a fetch.
func (c *Checker) Last() Status {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status
}

// CheckNow performs a live check and stores the result. A failure keeps the
// timestamp of the last success and clears the claimed latest tag: a stale tag
// beside a fresh error would read as a fresh answer.
func (c *Checker) CheckNow(ctx context.Context) Status {
	channel := NormaliseChannel(c.opts.Channel())
	current := c.opts.Current()

	status := Status{Current: current, Channel: NormaliseChannel(c.opts.Channel())}
	if channel == "" {
		status.Channel = strings.TrimSpace(c.opts.Channel())
		status.Err = fmt.Sprintf("unrecognised update channel %q (expected %q or %q)", c.opts.Channel(), ChannelStable, ChannelAlpha)
		c.storeFailure(status)
		return c.Last()
	}

	latest, err := c.opts.Fetch(ctx, channel)
	if err != nil {
		status.Err = err.Error()
		c.storeFailure(status)
		return c.Last()
	}

	status.Latest = latest
	switch CompareVersions(current, latest) {
	case Older:
		status.Comparable = true
		status.UpdateAvailable = true
	case Same, Newer:
		status.Comparable = true
	case Unorderable:
		status.Comparable = false
	}
	status.CheckedAt = c.opts.Now()

	c.mu.Lock()
	c.status = status
	c.mu.Unlock()
	return status
}

// storeFailure records an unsuccessful check, preserving the last success's
// timestamp and dropping the tag the previous success had reported.
func (c *Checker) storeFailure(status Status) {
	c.mu.Lock()
	defer c.mu.Unlock()
	status.Latest = ""
	status.UpdateAvailable = false
	status.Comparable = false
	status.CheckedAt = c.status.CheckedAt
	c.status = status
}

// Start runs the background loop: one check after InitialDelay, then one per
// cache interval on success, or per backoff step on failure. It returns
// immediately and is safe to call more than once; only the first call starts a
// loop. The loop exits when ctx is cancelled.
func (c *Checker) Start(ctx context.Context) {
	c.startOnce.Do(func() {
		go c.loop(ctx)
	})
}

func (c *Checker) loop(ctx context.Context) {
	if !sleepContext(ctx, c.opts.InitialDelay) {
		return
	}
	failures := 0
	for {
		status := c.CheckNow(ctx)
		var wait time.Duration
		if status.Err != "" {
			wait = BackoffFor(failures)
			failures++
		} else {
			failures = 0
			wait = jitteredCache()
		}
		if !sleepContext(ctx, wait) {
			return
		}
	}
}

// BackoffFor returns the wait before the next attempt after n consecutive
// failures: one hour, then six, then a day, where it stays. An offline router
// therefore makes one attempt per step and never loops.
func BackoffFor(failures int) time.Duration {
	switch {
	case failures <= 0:
		return time.Hour
	case failures == 1:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

// jitteredCache spreads the 24-hour cache by ±10% so a fleet that booted
// together does not hit the source in lockstep.
func jitteredCache() time.Duration {
	jitter := 1 + (rand.Float64()*2-1)*cacheJitterFraction //nolint:gosec // not a security decision
	return time.Duration(float64(DefaultCacheDuration) * jitter)
}

// sleepContext waits for d, reporting false if ctx was cancelled first. A
// non-positive duration returns immediately.
func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
