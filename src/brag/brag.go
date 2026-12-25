// Package brag implements the generic, opt-in, rate-limited brag/wifistr
// publisher. It publishes only coarse operator-approved aggregates and open
// guest-network metadata: no credentials, private SSIDs, MAC/IP, exact GPS,
// per-user flows, payloads, topology graphs or secrets.
package brag

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

const (
	KindProfile = 0
	KindNote    = 1
	KindStatus  = 30078
	// KindWifistr is the OpenWiFi/wifistr network advertisement kind.
	KindWifistr = 38787

	MaxGeohashLen = 5
)

var geohashChars = "0123456789bcdefghjkmnpqrstuvwxyz"
var aggregateKeyRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// Config is the opt-in publisher policy. Relays and geohash are runtime data;
// no hardcoded relay or location lives in this package.
type Config struct {
	Enabled       bool          `json:"enabled"`
	Geohash       string        `json:"geohash,omitempty"`
	Relays        []string      `json:"relays,omitempty"`
	MinInterval   time.Duration `json:"min_interval,omitempty"`
	MaxPerHour    int           `json:"max_per_hour,omitempty"`
	WifistrRelays []string      `json:"wifistr_relays,omitempty"`
}

func (c Config) withDefaults() Config {
	if c.MinInterval <= 0 {
		c.MinInterval = time.Hour
	}
	if c.MaxPerHour <= 0 {
		c.MaxPerHour = 2
	}
	return c
}

// ValidateGeohash enforces an explicitly operator-supplied coarse geohash.
// Exact coordinates and geohashes longer than 5 chars are refused.
func ValidateGeohash(gh string) error {
	if gh == "" {
		return fmt.Errorf("publishing requires an operator-supplied coarse geohash (no IP/geo fallback)")
	}
	if len(gh) > MaxGeohashLen {
		return fmt.Errorf("geohash %q is too precise (%d chars, max %d): publish coarse location only", gh, len(gh), MaxGeohashLen)
	}
	for _, r := range strings.ToLower(gh) {
		if !strings.ContainsRune(geohashChars, r) {
			return fmt.Errorf("geohash %q contains invalid character %q", gh, r)
		}
	}
	return nil
}

// GeohashTags publishes each coarse prefix, matching wifistr's g-tag style.
func GeohashTags(gh string) nostr.Tags {
	gh = strings.ToLower(strings.TrimSpace(gh))
	var tags nostr.Tags
	for i := 1; i <= len(gh); i++ {
		tags = append(tags, nostr.Tag{"g", gh[:i]})
	}
	return tags
}

func sign(sk string, ev nostr.Event) (nostr.Event, error) {
	if len(sk) != 64 {
		return nostr.Event{}, fmt.Errorf("publisher signing key must be 64 hex chars")
	}
	ev.CreatedAt = nostr.Now()
	if err := ev.Sign(sk); err != nil {
		return nostr.Event{}, fmt.Errorf("sign kind %d: %w", ev.Kind, err)
	}
	return ev, nil
}

// BuildProfile builds kind-0 profile metadata (replaceable), with no location
// beyond the explicit coarse geohash tag.
func BuildProfile(sk, name, about, geohash string) (nostr.Event, error) {
	if err := ValidateGeohash(geohash); err != nil {
		return nostr.Event{}, err
	}
	content, _ := json.Marshal(map[string]string{"name": strings.TrimSpace(name), "about": strings.TrimSpace(about)})
	ev := nostr.Event{Kind: KindProfile, Content: string(content), Tags: GeohashTags(geohash)}
	return sign(sk, ev)
}

// BuildMilestone builds a kind-1 note describing aggregate milestone counters.
// Content is structured JSON, not free-form user data; keys/values are checked.
func BuildMilestone(sk, summary, geohash string, aggregates map[string]uint64) (nostr.Event, error) {
	if err := ValidateGeohash(geohash); err != nil {
		return nostr.Event{}, err
	}
	if err := validateAggregates(aggregates); err != nil {
		return nostr.Event{}, err
	}
	content, _ := json.Marshal(map[string]interface{}{
		"summary":    strings.TrimSpace(summary),
		"aggregates": aggregates,
	})
	tags := append(GeohashTags(geohash), nostr.Tag{"t", "tollgate"}, nostr.Tag{"t", "brag"})
	ev := nostr.Event{Kind: KindNote, Content: string(content), Tags: tags}
	return sign(sk, ev)
}

// BuildStatus builds the optional replaceable kind-30078 aggregate status.
func BuildStatus(sk, geohash string, aggregates map[string]uint64) (nostr.Event, error) {
	if err := ValidateGeohash(geohash); err != nil {
		return nostr.Event{}, err
	}
	if err := validateAggregates(aggregates); err != nil {
		return nostr.Event{}, err
	}
	content, _ := json.Marshal(map[string]interface{}{"aggregates": aggregates})
	tags := append(nostr.Tags{nostr.Tag{"d", "tollgate-brag-status"}}, GeohashTags(geohash)...)
	ev := nostr.Event{Kind: KindStatus, Content: string(content), Tags: tags}
	return sign(sk, ev)
}

func validateAggregates(a map[string]uint64) error {
	if len(a) > 32 {
		return fmt.Errorf("too many aggregate counters (%d, max 32)", len(a))
	}
	for k := range a {
		if !aggregateKeyRE.MatchString(k) {
			return fmt.Errorf("aggregate key %q is not an allowed coarse counter name", k)
		}
		if strings.Contains(k, "mac") || strings.Contains(k, "ip") || strings.Contains(k, "peer") || strings.Contains(k, "user") {
			return fmt.Errorf("aggregate key %q looks like user/topology data; public brag is aggregate only", k)
		}
	}
	return nil
}

// IsPrivateLike rejects management/private network names.
func IsPrivateLike(ssid string) bool {
	s := strings.ToLower(strings.TrimSpace(ssid))
	return s == "private" || strings.HasPrefix(s, "private-") || strings.HasPrefix(s, "!private-")
}

// BuildWifistrEvent builds a kind-38787 open/captive network advertisement for
// the operator's own guest SSID. Credentials can never be expressed: there is
// no password/key field, security is None, and the management/private SSID is
// refused. A geohash is mandatory.
func BuildWifistrEvent(sk, ssid, geohash string, captive bool) (nostr.Event, error) {
	if err := ValidateGeohash(geohash); err != nil {
		return nostr.Event{}, err
	}
	ssid = strings.TrimSpace(ssid)
	if ssid == "" {
		return nostr.Event{}, fmt.Errorf("wifistr publish requires an explicit guest SSID")
	}
	if IsPrivateLike(ssid) {
		return nostr.Event{}, fmt.Errorf("refusing to publish the management/private SSID %q", ssid)
	}
	c := "false"
	if captive {
		c = "true"
	}
	tags := append(nostr.Tags{
		{"ssid", ssid},
		{"security", "None"},
		{"c", c},
		{"h", "false"},
	}, GeohashTags(geohash)...)
	ev := nostr.Event{Kind: KindWifistr, Content: "", Tags: tags}
	return sign(sk, ev)
}

// Publisher enforces opt-in, coarse geohash, relay presence and a per-kind
// rate limit. Publish functions are injectable so tests never use a live relay.
type Publisher struct {
	cfg     Config
	sk      string
	publish func(ctx context.Context, relays []string, evt nostr.Event) error
	now     func() time.Time
	mu      sync.Mutex
	sent    map[int][]time.Time
}

// NewPublisher builds a publisher. publishFn must actually deliver the event;
// production uses PublishToRelays.
func NewPublisher(cfg Config, skHex string, publishFn func(context.Context, []string, nostr.Event) error) *Publisher {
	return &Publisher{cfg: cfg.withDefaults(), sk: skHex, publish: publishFn, now: time.Now, sent: map[int][]time.Time{}}
}

// SetNow injects a clock for deterministic rate-limit tests.
func (p *Publisher) SetNow(now func() time.Time) { p.now = now }

func (p *Publisher) allow(kind int, relays []string) error {
	if !p.cfg.Enabled {
		return fmt.Errorf("brag publishing is disabled (opt-in only)")
	}
	if err := ValidateGeohash(p.cfg.Geohash); err != nil {
		return err
	}
	if len(relays) == 0 {
		return fmt.Errorf("no relay configured for publishing")
	}
	now := p.now()
	cutoff := now.Add(-time.Hour)
	kept := p.sent[kind][:0]
	for _, t := range p.sent[kind] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	p.sent[kind] = kept
	if len(kept) >= p.cfg.MaxPerHour {
		return fmt.Errorf("brag rate limit reached for kind %d (%d/hour)", kind, p.cfg.MaxPerHour)
	}
	if len(kept) > 0 && now.Sub(kept[len(kept)-1]) < p.cfg.MinInterval {
		return fmt.Errorf("brag rate limit: kind %d published less than %s ago", kind, p.cfg.MinInterval)
	}
	p.sent[kind] = append(p.sent[kind], now)
	return nil
}

// PublishProfile/PublishMilestone/PublishStatus/PublishWifistr are the only
// public write methods. Each enforces opt-in/geohash/rate limits before signing.
func (p *Publisher) PublishProfile(ctx context.Context, name, about string) error {
	if err := p.allow(KindProfile, p.cfg.Relays); err != nil {
		return err
	}
	ev, err := BuildProfile(p.sk, name, about, p.cfg.Geohash)
	if err != nil {
		return err
	}
	return p.publish(ctx, p.cfg.Relays, ev)
}

func (p *Publisher) PublishStatus(ctx context.Context, aggregates map[string]uint64) error {
	if err := p.allow(KindStatus, p.cfg.Relays); err != nil {
		return err
	}
	ev, err := BuildStatus(p.sk, p.cfg.Geohash, aggregates)
	if err != nil {
		return err
	}
	return p.publish(ctx, p.cfg.Relays, ev)
}

func (p *Publisher) PublishMilestone(ctx context.Context, summary string, aggregates map[string]uint64) error {
	if err := p.allow(KindNote, p.cfg.Relays); err != nil {
		return err
	}
	ev, err := BuildMilestone(p.sk, summary, p.cfg.Geohash, aggregates)
	if err != nil {
		return err
	}
	return p.publish(ctx, p.cfg.Relays, ev)
}

func (p *Publisher) PublishWifistr(ctx context.Context, ssid string, captive bool) error {
	relays := p.cfg.WifistrRelays
	if len(relays) == 0 {
		relays = p.cfg.Relays
	}
	if err := p.allow(KindWifistr, relays); err != nil {
		return err
	}
	ev, err := BuildWifistrEvent(p.sk, ssid, p.cfg.Geohash, captive)
	if err != nil {
		return err
	}
	return p.publish(ctx, relays, ev)
}

// PublishToRelays is the production delivery seam (go-nostr SimplePool).
func PublishToRelays(ctx context.Context, relays []string, evt nostr.Event) error {
	pool := nostr.NewSimplePool(ctx)
	accepted := 0
	var lastErr error
	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for res := range pool.PublishMany(timeoutCtx, relays, evt) {
		if res.Error != nil {
			lastErr = res.Error
			continue
		}
		accepted++
	}
	if accepted == 0 {
		if lastErr != nil {
			return fmt.Errorf("publish kind %d accepted by 0 of %d relays: %w", evt.Kind, len(relays), lastErr)
		}
		return fmt.Errorf("publish kind %d accepted by 0 of %d relays", evt.Kind, len(relays))
	}
	return nil
}
