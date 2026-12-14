// Venue consent: the half of the upstream manifest that asks the venue rather
// than the operator.
//
// The operator-side manifest (#1264) records that a human reviewed an access
// point. This file adds the network's own answer: a consent record published at
// the venue's HTTPS origin, which the router fetches and checks, plus the
// transport precondition the rule requires before any upstream is used.
//
// Two properties are deliberate:
//
//   - The record is fetched from the URL the operator configured, over TLS,
//     and never from anything the network supplies. A captive portal cannot
//     redirect this to somewhere it controls.
//   - A venue entry with no tunnel, or with a tunnel whose handshake is stale,
//     is refused regardless of what the record says. The tunnel is what keeps
//     the gateway from watching customer traffic; consent does not substitute
//     for it, and neither substitutes for the other.
package wireless_gateway_manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/openwifi_source"
	"github.com/sirupsen/logrus"
)

// maxConsentRecordBytes bounds the fetched record. A consent file is a handful
// of fields; anything larger is not one, and must not be read into memory.
const maxConsentRecordBytes = 8 << 10

// ConsentFetcher fetches a venue's published consent record.
type ConsentFetcher interface {
	Record(ctx context.Context, rawURL string) (*openwifi_source.ConsentRecord, error)
}

// TransportSource reports the transport state for a venue's declared tunnel.
type TransportSource interface {
	TransportFor(tunnel string) openwifi_source.Transport
}

// HTTPConsentFetcher fetches consent records over TLS and caches them.
//
// The cache is what keeps a scan cycle from hammering a venue's web server: the
// manifest is consulted on every scan, and a 30 s scan interval would otherwise
// be a request every 30 s per venue. Records are cached for at most their own
// expiry, so a venue that withdraws consent stops being usable at least as
// quickly as it promised.
type HTTPConsentFetcher struct {
	Client *http.Client
	// TTL bounds how long a record is reused when its own expiry is further
	// out. Zero uses the package default.
	TTL time.Duration
	// now is a clock seam; nil means time.Now.
	now func() time.Time

	mu    sync.Mutex
	cache map[string]consentCacheEntry
}

type consentCacheEntry struct {
	record  *openwifi_source.ConsentRecord
	expires time.Time
	fetched time.Time
}

const defaultConsentTTL = 10 * time.Minute

// Record returns the consent record at rawURL, from cache when it is fresh.
func (f *HTTPConsentFetcher) Record(ctx context.Context, rawURL string) (*openwifi_source.ConsentRecord, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("consent: empty url")
	}
	// TLS only, and checked before any network call: a plaintext consent file
	// could be rewritten by the very gateway this is meant to be independent of.
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("consent: parse url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("consent: refusing non-https url %q", u.Scheme)
	}

	now := time.Now()
	if f.now != nil {
		now = f.now()
	}
	f.mu.Lock()
	if f.cache == nil {
		f.cache = map[string]consentCacheEntry{}
	}
	if hit, ok := f.cache[rawURL]; ok && now.Before(hit.expires) {
		rec := hit.record
		f.mu.Unlock()
		return rec, nil
	}
	f.mu.Unlock()

	client := f.Client
	if client == nil {
		client = &http.Client{
			Timeout: 10 * time.Second,
			// A redirect to another host or to plaintext is a refusal, not a
			// follow: the record must come from where the operator pointed.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("consent: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("consent: fetch: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("consent: %s returned %s", rawURL, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxConsentRecordBytes+1))
	if err != nil {
		return nil, fmt.Errorf("consent: read: %w", err)
	}
	if len(body) > maxConsentRecordBytes {
		return nil, fmt.Errorf("consent: record exceeds %d bytes", maxConsentRecordBytes)
	}

	rec, err := openwifi_source.ParseConsentRecord(body)
	if err != nil {
		return nil, fmt.Errorf("consent: %w", err)
	}

	ttl := f.TTL
	if ttl <= 0 {
		ttl = defaultConsentTTL
	}
	expiry := now.Add(ttl)
	if !rec.Expires.IsZero() && rec.Expires.Before(expiry) {
		expiry = rec.Expires
	}

	f.mu.Lock()
	f.cache[rawURL] = consentCacheEntry{record: &rec, expires: expiry, fetched: now}
	f.mu.Unlock()

	return &rec, nil
}

// SetVenueConsent wires the two externals the venue decision needs. Both are
// optional: leaving either unset means a venue entry that carries a consent URL
// is refused rather than assumed to be fine.
func (um *UpstreamManager) SetVenueConsent(f ConsentFetcher, t TransportSource) {
	um.consentFetcher = f
	um.transportSource = t
}

// SetVenueManifestForTest replaces the venue manifest for a caller outside this
// package. Production fills it from config at construction; the CLI tests need
// to supply a manifest without a ConfigManager.
func (um *UpstreamManager) SetVenueManifestForTest(manifest []ConsentEntry) {
	um.config.ConsentManifest = manifest
}

// ExplainVenue reports whether a venue would be admitted right now, and why.
// It runs the same decision the candidate filter runs, and changes nothing:
// no join, no config write, no cached state.
func (um *UpstreamManager) ExplainVenue(ssid, encryption string) (bool, string) {
	return um.venueAllows(NetworkInfo{SSID: ssid, Encryption: encryption})
}

// venueAllows is the full decision for one candidate: the operator-side
// manifest, then the venue's own record, then the transport.
//
// The base decision is left exactly as #1264 defined it. Everything this
// function adds applies only to an entry that carries a consent URL, so a
// manifest without venue records behaves as it did before.
func (um *UpstreamManager) venueAllows(net NetworkInfo) (bool, string) {
	entry := consentEntryFor(net.SSID, um.config.ConsentManifest)
	base, baseReason := consentAllowsNetwork(net.SSID, net.Encryption, um.config.ConsentManifest, um.config.AllowAnyOpen)

	if entry == nil || strings.TrimSpace(entry.ConsentURL) == "" {
		return base, baseReason
	}

	// Auto-approval upgrades a per-session refusal, and nothing else: an entry
	// with no record, or one the manifest does not name at all, is not
	// something auto-approval can consent to on the operator's behalf.
	autoUpgrade := um.config.AutoApproveConsented && baseReason == "per-session"
	if !base && !autoUpgrade {
		return false, baseReason
	}

	if um.consentFetcher == nil {
		return false, "no-consent-fetcher"
	}
	if um.transportSource == nil {
		return false, "no-transport-source"
	}

	transport := um.transportSource.TransportFor(entry.Tunnel)

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	rec, err := um.consentFetcher.Record(ctx, entry.ConsentURL)
	if err != nil || rec == nil {
		logger.WithFields(logrus.Fields{
			"ssid":        net.SSID,
			"consent_url": entry.ConsentURL,
			"error":       err,
		}).Debug("Venue consent record unavailable")
		return false, "consent-unavailable"
	}

	ok, reason := openwifi_source.AdmitDeclared(
		openwifi_source.Candidate{SSID: net.SSID, Open: isExplicitlyOpen(net.Encryption)},
		*rec,
		transport,
		um.now(),
	)
	if !ok {
		return false, string(reason)
	}
	return true, "venue-consent:" + string(reason)
}

// isExplicitlyOpen matches the encryption spellings the manifest policy already
// treats as open. An empty value is unknown, not open, and must not take the
// open short-circuit in the rule.
func isExplicitlyOpen(encryption string) bool {
	switch strings.ToLower(strings.TrimSpace(encryption)) {
	case "none", "open":
		return true
	default:
		return false
	}
}

// consentAllows logs why a candidate was skipped and returns the decision.
func (um *UpstreamManager) consentAllows(net NetworkInfo) bool {
	ok, reason := um.venueAllows(net)
	if !ok {
		logger.WithFields(logrus.Fields{
			"ssid":   net.SSID,
			"bssid":  net.BSSID,
			"reason": reason,
		}).Debug("Skipping upstream: consent or transport precondition not met")
	}
	return ok
}
