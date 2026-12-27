package merchant

import (
	"encoding/json"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollwallet"
)

const (
	defaultRecoveryThreshold uint8 = 3
	probeTimeout                   = 30 * time.Second
	probeInterval                  = 5 * time.Minute

	// A mint leaves the reachable set only after this many consecutive failed
	// probes, symmetric with recoveryThreshold on the other side. Recovery
	// already required 3 successes; the failure side required 1, so a single
	// bad probe removed the mint — and on a single-mint deployment that empties
	// the set and stops sales. With the 5-minute cadence the trade is explicit:
	// a genuinely dead mint means up to ~10 minutes of failed purchases, which
	// is the price of never stopping sales because of one transient answer.
	defaultFailureThreshold uint8 = 3

	// persistentThrottleProbes is the number of consecutive throttled probes
	// (HTTP 429 on /v1/keysets) after which a mint is treated as *persistently*
	// throttled and taken out of the advertisement. This is the escape hatch for
	// the gap the "a mint that answers 429 is busy, not broken" fix left open: a
	// front that answers 429 to everything makes the mint reachable for ever, so
	// it stays advertised, the customer's client keeps picking it out of
	// price_per_step, every purchase fails, and nothing self-heals — the
	// aggressive 15-second probe mode only arms when the reachable set is EMPTY.
	//
	// 6 probes at the 5-minute proactive cadence is a ~30-minute window with no
	// successful probe. That is the bottom of the 30-60 minute range the escape
	// hatch was specified with, chosen so: (a) a burst of 429 — the thing the
	// merchant's own outbound budget, mintQuoteBudget, exists to absorb — is over
	// long before it, (b) half an hour of "this mint cannot serve a single
	// customer" is well past the point where an on-router reseller should keep
	// offering it, and (c) it is short enough that a mint that comes back is
	// re-admitted the moment it answers, so the cost of being wrong is bounded by
	// next probe. The streak resets on any OK probe, so it *is* the
	// no-success window. Overridable per router with
	// TOLLGATE_PERSISTENT_THROTTLE_PROBES (this file's knobs are per-instance
	// fields so tests can shorten them; the environment is read once, in the
	// constructor).
	defaultPersistentThrottleProbes uint8 = 6

	// retryAfterCap is the default ceiling on how long a mint's own Retry-After
	// may hold our probes off. The header is untrusted input: a front answering
	// "Retry-After: 86400" must not be able to stop us re-probing the mint for
	// ever, or the persistently-throttled state it reports could never clear. The
	// cap is a multiple of the proactive cadence (6 x 5 minutes) rather than a
	// fraction of it, so an honest Retry-After is honoured in full at the default
	// cadence while a bogus one still lets us re-learn the mint's state within
	// half an hour. Overridable per router with
	// TOLLGATE_RETRY_AFTER_CAP_SECONDS.
	defaultRetryAfterCap = 30 * time.Minute

	// Aggressive retry: when no mints are reachable at startup (e.g. WiFi STA
	// not yet connected) OR after a runtime downgrade to degraded mode, probe
	// every 15s with immediate recovery (threshold=1) for up to 5 minutes.
	// This complements the OpenWrt hotplug script that restarts tollgate when
	// the wwan interface comes up, and keeps a transient mint blip from
	// stranding the service in degraded mode for a whole proactive cycle
	// (~13 min observed in the field, #429). The live values live on the
	// tracker struct (per-instance, settable before any loop starts) so tests
	// can shorten them without package-level mutable state.
	aggressiveProbeInterval = 15 * time.Second
	aggressiveProbeTimeout  = 10 * time.Second
	aggressiveDuration      = 5 * time.Minute

	// defaultStartupProbeBudget bounds the whole initial probe, i.e. how long
	// the process may spend before it binds its API. Probing every mint to its
	// own probeTimeout is what made a cold boot blind: when the uplink is not up
	// yet, every probe burns the full client timeout, so N mints cost N x
	// probeTimeout before net/http ever reaches ListenAndServe (measured with
	// this binary on a host, 7 mints and 7 non-answering fronts: 210 s during
	// which :2121 and /var/run/tollgate.sock do not exist while procd's status
	// already reports "running" — the process is alive, the money path is not).
	//
	// One probeTimeout is the default because that is exactly the chance a mint
	// gets today; mints the budget never reaches are LEFT UNLEARNED rather than
	// marked failed (see RunInitialProbe), so the aggressive 15 s loop and the
	// proactive loop learn their real state and the degraded -> full upgrade
	// path is unchanged. Overridable per router with
	// TOLLGATE_STARTUP_PROBE_BUDGET_SECONDS.
	defaultStartupProbeBudget = 30 * time.Second
)

type mintConfigProvider interface {
	GetConfig() *config_manager.Config
}

type MintHealthTracker struct {
	mu                    sync.RWMutex
	reachableMints        map[string]bool
	consecutiveSuccesses  map[string]uint8
	consecutiveFailures   map[string]uint8
	httpClient            *http.Client
	configProvider        mintConfigProvider
	recoveryThreshold     uint8
	failureThreshold      uint8
	onFirstReachable      func()
	hadReachableMint      bool
	onReachableSetChanged func()
	reachableCount        int
	stopCh                chan struct{}
	aggressiveArmed       bool
	aggressiveInterval    time.Duration
	aggressiveTimeout     time.Duration
	aggressiveWindow      time.Duration

	// startupProbeBudget caps the total wall time RunInitialProbe may spend.
	// A field rather than a constant read at the call site so a router can tune
	// it and a test can shorten it without sleeping for probeTimeout.
	startupProbeBudget time.Duration

	// The throttle side of the same question. A 429 is reachable evidence, so it
	// never counts as a failure; these fields record what it *does* mean — that
	// the mint is serving nobody — so a front that answers 429 for ever can be
	// taken out of the advertisement without pretending the mint is down.
	//
	// consecutiveThrottles is reset by any OK probe, which makes a running streak
	// a "throttled on every probe" window by construction. throttleStreakStart is
	// when that window opened and lastSuccess is the last probe the mint served,
	// so the demotion can be logged with the window it is based on.
	consecutiveThrottles     map[string]uint8
	throttleStreakStart      map[string]time.Time
	lastSuccess              map[string]time.Time
	persistentlyThrottled    map[string]bool
	persistentThrottleProbes uint8
	// quoteDemoted holds mints whose invoice-creation endpoint (not just the
	// keysets probe) failed with a rate-limit answer. They stay reachable and
	// registered so the mint's stored e-cash remains usable, but are omitted
	// from the customer-facing advertisement until a quote succeeds again.
	quoteDemoted map[string]bool

	// closingMints holds mints detected as closing/sunset (NUT-04/NUT-05
	// disabled in /v1/info, or a closing/sunset refusal on quote creation).
	// Closing is sticky: keysets probes cannot re-admit the mint, and it is
	// omitted from the advertisement while its wallet balance/records are
	// preserved for the operator to migrate or export. ClearClosingMint is the
	// explicit operator override.
	closingMints map[string]string
	// closingStatePath is where sticky closing classifications are persisted
	// so a quote-refusal closing mint stays excluded across service restarts
	// and reboots. Empty disables persistence (unit tests constructing the
	// tracker directly); production sets it next to the wallet/config files.
	closingStatePath string

	// retryAfterCap is how long a mint's own Retry-After may hold our probes off
	// (see defaultRetryAfterCap). A field rather than a constant read at the call
	// site so a router can tune it and a test can shorten it — the same shape the
	// aggressive-retry timings use.
	retryAfterCap time.Duration

	// nextProbeAfter holds the not-before time a mint's own Retry-After asked
	// for, so a 429 that says "come back in ten minutes" is not answered with a
	// probe every five. It is keyed by the configured mint URL, so it is bounded
	// by the config.
	nextProbeAfter map[string]time.Time

	// clock is the tracker's notion of now. Production leaves it at time.Now; a
	// test replaces it so a Retry-After window is driven without sleeping.
	clock func() time.Time
}

func NewMintHealthTracker(configProvider mintConfigProvider) *MintHealthTracker {
	// The two escape-hatch values are overridable per router (see the constants
	// above). A nonsensical override degrades to the documented default rather
	// than wrapping: envIntOr already refuses a non-positive one, and a probe
	// count above the counter's range would otherwise cast to something small and
	// demote a mint almost immediately.
	probes := envIntOr("TOLLGATE_PERSISTENT_THROTTLE_PROBES", int(defaultPersistentThrottleProbes))
	if probes > math.MaxUint8 {
		probes = int(defaultPersistentThrottleProbes)
	}
	capSeconds := envIntOr("TOLLGATE_RETRY_AFTER_CAP_SECONDS", int(defaultRetryAfterCap/time.Second))

	return &MintHealthTracker{
		reachableMints:       make(map[string]bool),
		consecutiveSuccesses: make(map[string]uint8),
		consecutiveFailures:  make(map[string]uint8),
		httpClient: &http.Client{
			Timeout: probeTimeout,
		},
		configProvider:    configProvider,
		recoveryThreshold: defaultRecoveryThreshold,
		failureThreshold:  defaultFailureThreshold,

		consecutiveThrottles:     make(map[string]uint8),
		throttleStreakStart:      make(map[string]time.Time),
		lastSuccess:              make(map[string]time.Time),
		persistentlyThrottled:    make(map[string]bool),
		persistentThrottleProbes: uint8(probes),
		quoteDemoted:             make(map[string]bool),
		closingMints:             make(map[string]string),
		nextProbeAfter:           make(map[string]time.Time),
		retryAfterCap:            time.Duration(capSeconds) * time.Second,

		clock: time.Now,

		aggressiveInterval: aggressiveProbeInterval,
		aggressiveTimeout:  aggressiveProbeTimeout,
		aggressiveWindow:   aggressiveDuration,

		startupProbeBudget: time.Duration(envIntOr("TOLLGATE_STARTUP_PROBE_BUDGET_SECONDS", int(defaultStartupProbeBudget/time.Second))) * time.Second,
	}
}

// now is the tracker's clock, with a nil guard so a zero-value tracker built in
// a test still works.
func (t *MintHealthTracker) now() time.Time {
	if t.clock == nil {
		return time.Now()
	}
	return t.clock()
}

func (t *MintHealthTracker) StartProactiveChecks() {
	t.mu.Lock()
	if t.stopCh != nil {
		t.mu.Unlock()
		return
	}
	t.stopCh = make(chan struct{})
	stopCh := t.stopCh
	needAggressive := t.reachableCount == 0
	t.mu.Unlock()

	go func() {
		if needAggressive {
			log.Printf("StartProactiveChecks: no reachable mints at startup — arming aggressive retry")
			t.ArmAggressiveRetry()
		}

		ticker := time.NewTicker(probeInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				t.runProactiveCheck()
			case <-stopCh:
				return
			}
		}
	}()
}

// ArmAggressiveRetry starts the aggressive (15 s) probe loop on a tracker
// that is already running proactive checks. Armed on the runtime downgrade
// path (#429): without it, recovery from a transient mint blip waits for
// the next 5-minute proactive cycle — a ~13-minute stuck-degraded window
// was observed live. On success the aggressive check fires the same
// first-reachable and set-changed callbacks as the proactive check, so a
// wired recovery trigger (see MerchantDegraded.WireRecoveryTrigger) fires
// within seconds. Idempotent: a second call while armed is a no-op.
func (t *MintHealthTracker) ArmAggressiveRetry() {
	t.mu.Lock()
	if t.stopCh == nil {
		t.mu.Unlock()
		log.Printf("ArmAggressiveRetry: proactive checks not running — nothing to arm")
		return
	}
	if t.aggressiveArmed {
		t.mu.Unlock()
		return
	}
	t.aggressiveArmed = true
	stopCh := t.stopCh
	t.mu.Unlock()

	done := t.runAggressiveRetry(stopCh)
	go func() {
		<-done
		t.mu.Lock()
		t.aggressiveArmed = false
		t.mu.Unlock()
	}()
}

func (t *MintHealthTracker) runAggressiveRetry(stopCh chan struct{}) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		aggressiveClient := &http.Client{Timeout: t.aggressiveTimeout}
		ticker := time.NewTicker(t.aggressiveInterval)
		defer ticker.Stop()
		timer := time.NewTimer(t.aggressiveWindow)
		defer timer.Stop()

		for {
			select {
			case <-ticker.C:
				if t.runAggressiveCheck(aggressiveClient) {
					log.Printf("runAggressiveRetry: mint became reachable, stopping aggressive mode")
					return
				}
			case <-timer.C:
				log.Printf("runAggressiveRetry: aggressive period ended (%v), falling back to normal interval", t.aggressiveWindow)
				return
			case <-stopCh:
				return
			}
		}
	}()
	return done
}

func (t *MintHealthTracker) Stop() {
	t.mu.Lock()
	if t.stopCh != nil {
		close(t.stopCh)
		t.stopCh = nil
	}
	t.mu.Unlock()
}

func (t *MintHealthTracker) IsReachable(mintURL string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.reachableMints[mintURL]
}

func (t *MintHealthTracker) GetReachableMintConfigs() []config_manager.MintConfig {
	config := t.configProvider.GetConfig()
	if config == nil {
		return nil
	}

	t.mu.RLock()
	defer t.mu.RUnlock()

	var reachable []config_manager.MintConfig
	for _, mint := range config.AcceptedMints {
		if t.reachableMints[mint.URL] && t.closingMints[mint.URL] == "" {
			reachable = append(reachable, mint)
		}
	}
	return reachable
}

func (t *MintHealthTracker) GetAllConfiguredMintConfigs() []config_manager.MintConfig {
	config := t.configProvider.GetConfig()
	if config == nil {
		return nil
	}
	return config.AcceptedMints
}

// IsPersistentlyThrottled reports whether mintURL is reachable but has answered
// 429 to every probe for the persistent window (see
// defaultPersistentThrottleProbes). Such a mint is up and must stay in the
// reachable set, in the wallet and in the registered mints — it is only kept out
// of the advertisement and off the payout path, both of which are decided where
// the customer's client picks a mint and where value leaves the wallet.
func (t *MintHealthTracker) IsPersistentlyThrottled(mintURL string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.persistentlyThrottled[mintURL]
}

// GetAdvertisedMintConfigs returns the mints a customer may pay with: the
// reachable set minus the persistently throttled mints, so a reseller router
// stops offering a mint whose front answers 429 to everything. The wallet and
// the reachable set are untouched — the mint is still up, and the customer's
// e-cash is still held there.
//
// The advertisement is never emptied: if dropping the persistently throttled
// mints would leave nothing to advertise, the reachable set is returned
// unchanged. A customer with no alternative is better served by a busy mint than
// by an empty advertisement — and the router cannot substitute a mint
// mid-purchase anyway, because the invoice must come from the mint that holds
// the customer's ecash.
func (t *MintHealthTracker) GetAdvertisedMintConfigs() []config_manager.MintConfig {
	config := t.configProvider.GetConfig()
	if config == nil {
		return nil
	}

	t.mu.RLock()
	defer t.mu.RUnlock()

	reachable := make([]config_manager.MintConfig, 0, len(config.AcceptedMints))
	advertised := make([]config_manager.MintConfig, 0, len(config.AcceptedMints))
	for _, mint := range config.AcceptedMints {
		if !t.reachableMints[mint.URL] || t.closingMints[mint.URL] != "" {
			continue
		}
		reachable = append(reachable, mint)
		if !t.persistentlyThrottled[mint.URL] && !t.quoteDemoted[mint.URL] {
			advertised = append(advertised, mint)
		}
	}

	if len(advertised) == 0 {
		return reachable
	}
	return advertised
}

// probeDue reports whether a mint may be probed now, given the wait it asked for
// with the last Retry-After it sent. A skipped probe learns nothing: the caller
// must leave every counter for that mint untouched.
func (t *MintHealthTracker) probeDue(mintURL string, now time.Time) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()

	notBefore, ok := t.nextProbeAfter[mintURL]
	return !ok || !now.Before(notBefore)
}

func (t *MintHealthTracker) MarkUnreachable(mintURL string) {
	t.mu.Lock()

	// A previously-reachable mint going down changes the reachable set: the
	// callback must fire here (#401), or the probe path's setChanged
	// comparison later runs against this already-updated count and the
	// degraded-mode transition is silently suppressed for the rest of the
	// outage whenever a payment observed it first.
	fireSetChanged := t.reachableMints[mintURL]
	if fireSetChanged {
		t.reachableCount--
	}
	t.reachableMints[mintURL] = false
	t.consecutiveSuccesses[mintURL] = 0

	var callback func()
	if fireSetChanged && t.onReachableSetChanged != nil {
		callback = t.onReachableSetChanged
	}
	t.mu.Unlock()

	if callback != nil {
		log.Printf("MarkUnreachable: reachable set changed (mint=%s), firing callback", mintURL)
		go callback()
	}
}

// resolveMintKey maps a caller's mint URL spelling to the configured mint key
// the tracker uses in its maps. Callers canonicalise URLs (e.g. adding a
// trailing slash) while AcceptedMints keeps the operator's spelling.
func (t *MintHealthTracker) resolveMintKey(mintURL string) string {
	if t.configProvider != nil {
		if config := t.configProvider.GetConfig(); config != nil {
			for _, mint := range config.AcceptedMints {
				if mint.URL == mintURL || tollwallet.MintURLMatches(mint.URL, mintURL) {
					return mint.URL
				}
			}
		}
	}
	return mintURL
}

type closingMintsStateFile struct {
	Version      int               `json:"version"`
	ClosingMints map[string]string `json:"closing_mints"`
}

// SetClosingMintsPath enables persistence of sticky closing-mint state at path
// and restores any previously persisted classifications before the initial
// probe runs. Restored mints are not re-probed/re-admitted until an explicit
// ClearClosingMint operator override.
func (t *MintHealthTracker) SetClosingMintsPath(path string) {
	if path == "" {
		return
	}
	var persisted map[string]string
	if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
		var state closingMintsStateFile
		if err := json.Unmarshal(data, &state); err == nil {
			persisted = state.ClosingMints
		} else {
			log.Printf("MINT LIFECYCLE: ignoring unreadable closing state file %s: %v", path, err)
		}
	}

	type restoredEntry struct{ url, reason string }
	var restored []restoredEntry
	t.mu.Lock()
	t.closingStatePath = path
	for url, reason := range persisted {
		url = strings.TrimSpace(url)
		if url == "" {
			continue
		}
		reason = strings.TrimSpace(reason)
		if reason == "" {
			reason = "mint is closing"
		}
		if _, exists := t.closingMints[url]; exists {
			continue
		}
		t.closingMints[url] = reason
		t.reachableMints[url] = false
		t.consecutiveSuccesses[url] = 0
		restored = append(restored, restoredEntry{url: url, reason: reason})
	}
	t.mu.Unlock()
	for _, entry := range restored {
		log.Printf("MINT LIFECYCLE: restored closing state for mint=%s (%s) — kept excluded from advertisement/customer mint list; wallet balance and mint record preserved for operator migration/export", entry.url, entry.reason)
	}
}

// persistClosingLocked atomically writes the current closing map to the
// configured path. Caller holds t.mu.
func (t *MintHealthTracker) persistClosingLocked() {
	if t.closingStatePath == "" {
		return
	}
	state := closingMintsStateFile{Version: 1, ClosingMints: make(map[string]string, len(t.closingMints))}
	for url, reason := range t.closingMints {
		state.ClosingMints[url] = reason
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		log.Printf("MINT LIFECYCLE: failed to encode closing state: %v", err)
		return
	}
	dir := filepath.Dir(t.closingStatePath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		log.Printf("MINT LIFECYCLE: failed to prepare closing state dir %s: %v", dir, err)
		return
	}
	tmp, err := os.CreateTemp(dir, ".closing-mints-*.tmp")
	if err != nil {
		log.Printf("MINT LIFECYCLE: failed to create closing state temp file: %v", err)
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		log.Printf("MINT LIFECYCLE: failed to chmod closing state temp file: %v", err)
		return
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		log.Printf("MINT LIFECYCLE: failed to write closing state: %v", err)
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		log.Printf("MINT LIFECYCLE: failed to sync closing state: %v", err)
		return
	}
	if err := tmp.Close(); err != nil {
		log.Printf("MINT LIFECYCLE: failed to close closing state temp file: %v", err)
		return
	}
	if err := os.Rename(tmpName, t.closingStatePath); err != nil {
		log.Printf("MINT LIFECYCLE: failed to persist closing state: %v", err)
		return
	}
	cleanup = false
}

// RecordQuoteClosing marks a mint as closing/sunset permanently (sticky) and
// removes it from the customer-facing set immediately. The mint's wallet
// balance/records are NOT deleted; an operator warning is logged once per
// mint transition. ClearClosingMint is the explicit override.
func (t *MintHealthTracker) RecordQuoteClosing(mintURL, reason string) {
	key := t.resolveMintKey(mintURL)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "mint is closing"
	}
	if len(reason) > 240 {
		reason = reason[:240] + "..."
	}
	t.mu.Lock()
	newly, fire := t.setClosingLocked(key, reason)
	var callback func()
	if fire && t.onReachableSetChanged != nil {
		callback = t.onReachableSetChanged
	}
	t.mu.Unlock()
	if newly {
		log.Printf("MINT LIFECYCLE: mint=%s is CLOSING/SUNSET (%s) — removed from advertisement/customer mint list; wallet balance and mint record preserved for operator migration/export", key, reason)
	}
	if callback != nil {
		go callback()
	}
}

func (t *MintHealthTracker) setClosingLocked(key, reason string) (newly bool, fireSetChanged bool) {
	_, existed := t.closingMints[key]
	t.closingMints[key] = reason
	fireSetChanged = t.reachableMints[key]
	if fireSetChanged {
		t.reachableCount--
	}
	t.reachableMints[key] = false
	t.consecutiveSuccesses[key] = 0
	t.consecutiveFailures[key] = t.failureThreshold
	delete(t.quoteDemoted, key)
	t.persistClosingLocked()
	return !existed, fireSetChanged
}

// IsClosing reports whether mintURL has been classified as closing/sunset and
// the operator-facing reason.
func (t *MintHealthTracker) IsClosing(mintURL string) (bool, string) {
	key := t.resolveMintKey(mintURL)
	t.mu.RLock()
	defer t.mu.RUnlock()
	reason := t.closingMints[key]
	return reason != "", reason
}

// GetClosingMints returns a copy of the closing/sunset map for health/CLI
// diagnostics.
func (t *MintHealthTracker) GetClosingMints() map[string]string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string]string, len(t.closingMints))
	for k, v := range t.closingMints {
		out[k] = v
	}
	return out
}

// ClearClosingMint is the explicit operator override: it removes the sticky
// closing classification so the next probe may re-admit the mint if it truly
// recovered.
func (t *MintHealthTracker) ClearClosingMint(mintURL string) {
	key := t.resolveMintKey(mintURL)
	t.mu.Lock()
	_, was := t.closingMints[key]
	delete(t.closingMints, key)
	if was {
		t.persistClosingLocked()
	}
	t.mu.Unlock()
	if was {
		log.Printf("MINT LIFECYCLE: operator cleared closing state for mint=%s; it will be re-probed", key)
	}
}

// isMintClosingError recognises terminal closure/sunset refusals from a mint's
// quote endpoint (e.g. Coinos: "This mint is closing. Deposits and Lightning
// withdrawals are off...").
func isMintClosingError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"mint is closing",
		"mint closing",
		"withdrawals are off",
		"lightning withdrawals are off",
		"mint is shutting down",
		"mint has closed",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// RecordQuoteFailure feeds an invoice-creation failure from RequestMintQuote
// back into mint health. A mint that passes the /v1/keysets probe can still
// fail /v1/mint/quote/bolt11:
//   - a rate-limit answer keeps the mint reachable and registered (its e-cash
//     is still valid) but removes it from the customer advertisement until a
//     quote succeeds again;
//   - any other mint failure marks it unreachable so it is no longer advertised
//     and the next customer chooses a working mint.
//
// Local refusals (ErrTooManyQuotes, ErrMintBusyLocal) never reach this method:
// they are decided before RequestMintQuote and say nothing about mint health.
func (t *MintHealthTracker) RecordQuoteFailure(mintURL string, err error) {
	key := t.resolveMintKey(mintURL)
	if isMintClosingError(err) {
		reason := "mint is closing"
		if err != nil {
			reason = strings.TrimSpace(err.Error())
			if len(reason) > 240 {
				reason = reason[:240] + "..."
			}
		}
		t.RecordQuoteClosing(key, reason)
		return
	}
	if isRateLimitError(err) {
		t.mu.Lock()
		t.quoteDemoted[key] = true
		if t.consecutiveThrottles[key] < math.MaxUint8 {
			t.consecutiveThrottles[key]++
		}
		if t.throttleStreakStart[key].IsZero() {
			t.throttleStreakStart[key] = t.now()
		}
		t.mu.Unlock()
		log.Printf("RecordQuoteFailure: mint=%s rate-limited invoice creation — removed from advertisement until a quote succeeds", key)
		return
	}
	log.Printf("RecordQuoteFailure: mint=%s failed invoice creation (%v) — marking unreachable", key, err)
	t.MarkUnreachable(key)
}

// RecordQuoteSuccess clears any quote-level demotion/unreachable state after
// the mint actually issued a quote. This is stronger evidence than a keysets
// probe: the mint just served the exact operation customers need.
func (t *MintHealthTracker) RecordQuoteSuccess(mintURL string) {
	key := t.resolveMintKey(mintURL)
	t.mu.Lock()
	if t.closingMints[key] != "" {
		t.mu.Unlock()
		return
	}
	delete(t.quoteDemoted, key)
	delete(t.persistentlyThrottled, key)
	t.consecutiveThrottles[key] = 0
	t.throttleStreakStart[key] = time.Time{}
	t.lastSuccess[key] = t.now()
	t.consecutiveFailures[key] = 0
	t.consecutiveSuccesses[key] = t.recoveryThreshold
	if !t.reachableMints[key] {
		t.reachableMints[key] = true
		t.reachableCount++
	}
	t.mu.Unlock()
}

// SetOnFirstReachableForDegraded registers a callback that fires once when a mint
// becomes reachable after starting with none. The hadReachableMint flag is reset to
// false so the callback fires on the first mint recovery — this is only meaningful
// for the degraded merchant path which starts with all mints unreachable.
func (t *MintHealthTracker) SetOnFirstReachableForDegraded(callback func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.onFirstReachable = callback
	t.hadReachableMint = false
}

func (t *MintHealthTracker) SetOnReachableSetChanged(callback func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.onReachableSetChanged = callback
}

func (t *MintHealthTracker) RunInitialProbe() {
	config := t.configProvider.GetConfig()
	if config == nil {
		return
	}

	now := t.now()
	// The initial probe is BOUNDED, and that bound is what makes the API bind.
	// New() runs this before main() reaches ListenAndServe, so an unbounded loop
	// here is a blind money path for as long as the slowest mints take: with the
	// uplink still coming up, every probe burns its full client timeout.
	budget := t.startupProbeBudget
	if budget <= 0 {
		budget = defaultStartupProbeBudget
	}
	deadline := time.Now().Add(budget)

	log.Printf("RunInitialProbe: probing %d mint(s), startup budget %s", len(config.AcceptedMints), budget)
	results := make(map[string]probeOutcome, len(config.AcceptedMints))
	waits := make(map[string]time.Duration, len(config.AcceptedMints))
	closingReasons := make(map[string]string, len(config.AcceptedMints))
	var unprobed []string
	for _, mint := range config.AcceptedMints {
		if isClosing, _ := t.IsClosing(mint.URL); isClosing {
			continue
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			unprobed = append(unprobed, mint.URL)
			continue
		}
		// Give the probe no more than the budget has left, so the last mint we
		// start cannot overshoot the bound by a whole probeTimeout.
		client := t.httpClient
		if remaining < probeTimeout {
			client = &http.Client{Timeout: remaining, Transport: t.httpClient.Transport}
		}
		var closingReason string
		results[mint.URL], waits[mint.URL], closingReason = t.probeMintOutcome(mint.URL, client)
		if closingReason != "" {
			closingReasons[mint.URL] = closingReason
		}
	}
	if len(unprobed) > 0 {
		// A probe that never happened learns nothing, so these mints keep their
		// zero state — they are NOT marked failed. That is the same convention
		// runProactiveCheck uses for a mint it skipped inside its Retry-After
		// window, and it is what keeps the degraded -> full upgrade honest: the
		// aggressive 15 s loop and the proactive loop are what learn the truth
		// about them.
		log.Printf("RunInitialProbe: startup budget %s exhausted — %d mint(s) not probed and left unlearned (%s)",
			budget, len(unprobed), strings.Join(unprobed, " "))
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	for url, outcome := range results {
		if outcome == probeClosing {
			t.setClosingLocked(url, closingReasons[url])
			log.Printf("MINT LIFECYCLE: mint=%s is CLOSING/SUNSET (%s) — removed from advertisement/customer mint list; wallet balance and mint record preserved for operator migration/export", url, closingReasons[url])
			continue
		}
		if t.closingMints[url] != "" {
			continue
		}
		if outcome.reachable() {
			t.reachableMints[url] = true
			t.consecutiveSuccesses[url] = t.recoveryThreshold
			t.consecutiveFailures[url] = 0
		} else {
			t.reachableMints[url] = false
			t.consecutiveSuccesses[url] = 0
			t.consecutiveFailures[url] = 1
		}
		// Only the throttle bookkeeping: the reachability counters above are
		// seeded by this probe itself, so folding the same answer into them a
		// second time would shift both thresholds by one.
		t.applyThrottleAnswerLocked(url, outcome, waits[url], now)
	}

	t.reachableCount = 0
	for _, mint := range config.AcceptedMints {
		if t.reachableMints[mint.URL] && t.closingMints[mint.URL] == "" {
			t.hadReachableMint = true
			t.reachableCount++
		}
	}
}

func (t *MintHealthTracker) RunProactiveCheck() {
	t.runProactiveCheck()
}

func (t *MintHealthTracker) runProactiveCheck() {
	config := t.configProvider.GetConfig()
	if config == nil {
		return
	}

	now := t.now()
	log.Printf("runProactiveCheck: probing %d mint(s)", len(config.AcceptedMints))
	results := make(map[string]probeOutcome, len(config.AcceptedMints))
	waits := make(map[string]time.Duration, len(config.AcceptedMints))
	closingReasons := make(map[string]string, len(config.AcceptedMints))
	// skipped holds the mints whose front told us to wait: they are not probed
	// and therefore learn nothing, so every counter for them must stay put
	// rather than being advanced on a probe that never happened.
	skipped := make(map[string]bool, len(config.AcceptedMints))
	for _, mint := range config.AcceptedMints {
		if isClosing, _ := t.IsClosing(mint.URL); isClosing {
			skipped[mint.URL] = true
			continue
		}
		if !t.probeDue(mint.URL, now) {
			log.Printf("runProactiveCheck: mint=%s is inside the wait its last Retry-After asked for — not probed", mint.URL)
			skipped[mint.URL] = true
			continue
		}
		var closingReason string
		results[mint.URL], waits[mint.URL], closingReason = t.probeMintOutcome(mint.URL, nil)
		if closingReason != "" {
			closingReasons[mint.URL] = closingReason
		}
	}

	t.mu.Lock()
	prevReachableCount := t.reachableCount

	var demoted []string
	var readmitted []string
	var closingLogged []string

	for _, mint := range config.AcceptedMints {
		if skipped[mint.URL] {
			continue
		}
		if results[mint.URL] == probeClosing {
			newly, _ := t.setClosingLocked(mint.URL, closingReasons[mint.URL])
			if newly {
				closingLogged = append(closingLogged, mint.URL)
			}
			continue
		}

		demotedNow, readmittedNow := t.applyThrottleAnswerLocked(mint.URL, results[mint.URL], waits[mint.URL], now)
		if demotedNow {
			demoted = append(demoted, mint.URL)
		}
		if readmittedNow {
			readmitted = append(readmitted, mint.URL)
		}

		// A throttled answer (HTTP 429) is not a failure: the mint is up and
		// rate-limiting us, which is information about load, not availability.
		// It counts as reachable evidence and never contributes to the
		// consecutive-failure count, so a local flood that drives the mint to
		// 429 cannot trip the merchant's self-downgrade.
		if results[mint.URL].reachable() {
			t.consecutiveSuccesses[mint.URL]++
			t.consecutiveFailures[mint.URL] = 0

			if !t.reachableMints[mint.URL] && t.consecutiveSuccesses[mint.URL] >= t.recoveryThreshold {
				t.reachableMints[mint.URL] = true
			}
		} else {
			t.consecutiveSuccesses[mint.URL] = 0
			failures := t.consecutiveFailures[mint.URL] + 1
			t.consecutiveFailures[mint.URL] = failures
			if failures >= t.failureThreshold {
				t.reachableMints[mint.URL] = false
			}
		}
	}

	newCount := 0
	for _, mint := range config.AcceptedMints {
		if t.reachableMints[mint.URL] && t.closingMints[mint.URL] == "" {
			newCount++
		}
	}

	setChanged := newCount != prevReachableCount
	t.reachableCount = newCount

	var callbacks []func()

	if !t.hadReachableMint && t.onFirstReachable != nil {
		for _, mint := range config.AcceptedMints {
			if t.reachableMints[mint.URL] {
				t.hadReachableMint = true
				callbacks = append(callbacks, t.onFirstReachable)
				break
			}
		}
	}

	if setChanged && t.onReachableSetChanged != nil {
		callbacks = append(callbacks, t.onReachableSetChanged)
	}

	t.mu.Unlock()

	for _, cb := range callbacks {
		log.Printf("runProactiveCheck: firing callback (hadReachable=%v, setChanged=%v)", t.hadReachableMint, setChanged)
		go cb()
	}

	for _, mintURL := range closingLogged {
		log.Printf("MINT LIFECYCLE: mint=%s is CLOSING/SUNSET (%s) — removed from advertisement/customer mint list; wallet balance and mint record preserved for operator migration/export", mintURL, closingReasons[mintURL])
	}
	for _, mintURL := range demoted {
		log.Printf("runProactiveCheck: mint=%s answered 429 to %d consecutive probes with no successful probe in that window — removing it from the advertisement; it stays reachable, registered and in the wallet, and the first successful probe re-admits it",
			mintURL, t.persistentThrottleProbes)
	}
	for _, mintURL := range readmitted {
		log.Printf("runProactiveCheck: mint=%s answered a probe again — re-admitted to the advertisement", mintURL)
	}
}

// runAggressiveCheck probes mints with immediate recovery (threshold=1).
// Returns true if a previously-unreachable mint became reachable.
func (t *MintHealthTracker) runAggressiveCheck(aggressiveClient *http.Client) bool {
	config := t.configProvider.GetConfig()
	if config == nil {
		return false
	}

	now := t.now()
	log.Printf("runAggressiveCheck: probing %d mint(s) with immediate recovery", len(config.AcceptedMints))
	results := make(map[string]probeOutcome, len(config.AcceptedMints))
	waits := make(map[string]time.Duration, len(config.AcceptedMints))
	closingReasons := make(map[string]string, len(config.AcceptedMints))
	skipped := make(map[string]bool, len(config.AcceptedMints))
	for _, mint := range config.AcceptedMints {
		if isClosing, _ := t.IsClosing(mint.URL); isClosing {
			skipped[mint.URL] = true
			continue
		}
		// The wait a mint asked for is honoured here too: this loop exists to
		// recover from an empty reachable set, not to defeat a mint's own
		// backpressure. A skipped mint is not probed, so it cannot be the one
		// that reports recovery.
		if !t.probeDue(mint.URL, now) {
			log.Printf("runAggressiveCheck: mint=%s is inside the wait its last Retry-After asked for — not probed", mint.URL)
			skipped[mint.URL] = true
			continue
		}
		var closingReason string
		results[mint.URL], waits[mint.URL], closingReason = t.probeMintOutcome(mint.URL, aggressiveClient)
		if closingReason != "" {
			closingReasons[mint.URL] = closingReason
		}
	}

	t.mu.Lock()
	prevReachableCount := t.reachableCount

	recovered := false
	for _, mint := range config.AcceptedMints {
		if skipped[mint.URL] {
			continue
		}
		if results[mint.URL] == probeClosing {
			newly, _ := t.setClosingLocked(mint.URL, closingReasons[mint.URL])
			if newly {
				log.Printf("MINT LIFECYCLE: mint=%s is CLOSING/SUNSET (%s) — removed from advertisement/customer mint list; wallet balance and mint record preserved for operator migration/export", mint.URL, closingReasons[mint.URL])
			}
			continue
		}
		t.applyThrottleAnswerLocked(mint.URL, results[mint.URL], waits[mint.URL], now)
		// Throttled (429) counts as reachable here too: this loop only runs
		// while nothing is reachable, and a mint that answers 429 is up.
		if results[mint.URL].reachable() {
			t.consecutiveSuccesses[mint.URL]++
			t.consecutiveFailures[mint.URL] = 0
			if !t.reachableMints[mint.URL] {
				t.reachableMints[mint.URL] = true
				recovered = true
			}
		} else {
			t.consecutiveSuccesses[mint.URL] = 0
			t.consecutiveFailures[mint.URL]++
			// Nothing to downgrade: aggressive mode only runs when the
			// reachable set is empty, so a failure here keeps the status quo.
		}
	}

	newCount := 0
	for _, mint := range config.AcceptedMints {
		if t.reachableMints[mint.URL] && t.closingMints[mint.URL] == "" {
			newCount++
		}
	}

	setChanged := newCount != prevReachableCount
	t.reachableCount = newCount

	var callbacks []func()

	if !t.hadReachableMint && t.onFirstReachable != nil {
		for _, mint := range config.AcceptedMints {
			if t.reachableMints[mint.URL] {
				t.hadReachableMint = true
				callbacks = append(callbacks, t.onFirstReachable)
				break
			}
		}
	}

	if setChanged && t.onReachableSetChanged != nil {
		callbacks = append(callbacks, t.onReachableSetChanged)
	}

	t.mu.Unlock()

	for _, cb := range callbacks {
		log.Printf("runAggressiveCheck: firing callback (hadReachable=%v, setChanged=%v)", t.hadReachableMint, setChanged)
		go cb()
	}

	return recovered
}

// probeOutcome classifies what a probe learned about a mint. The distinction
// between "the mint is broken" and "the mint is busy" is the whole point: a
// rate-limit answer proves the mint is UP, and treating it as an outage is what
// turns our own flood into a sales outage on a single-mint deployment.
type probeOutcome uint8

const (
	// probeOK: a 2xx answer carrying usable keysets.
	probeOK probeOutcome = iota
	// probeThrottled: HTTP 429 — reachable, but asking us to slow down.
	probeThrottled
	// probeClosing: the mint reports closing/sunset (NUT-04/NUT-05 disabled in
	// /v1/info). It is not a transient outage: it is removed permanently until
	// an operator override, with wallet balance/records preserved.
	probeClosing
	// probeFailed: no answer, a transport error, or a non-429 non-2xx status.
	probeFailed
)

// reachable reports whether this outcome is evidence that the mint is up.
func (o probeOutcome) reachable() bool { return o == probeOK || o == probeThrottled }

func (t *MintHealthTracker) probeMint(mintURL string) bool {
	outcome, _, _ := t.probeMintOutcome(mintURL, nil)
	return outcome.reachable()
}

// probeMintWith is the pre-existing boolean seam, kept as a wrapper for callers
// that only need "is it usable".
func (t *MintHealthTracker) probeMintWith(mintURL string, client *http.Client) bool {
	outcome, _, _ := t.probeMintOutcome(mintURL, client)
	return outcome.reachable()
}

// applyThrottleAnswerLocked folds the throttle half of one probe answer into the
// tracker state and reports whether this answer moved the mint out of, or back
// into, the advertisement. The caller holds t.mu. The reachability counters are
// deliberately not touched here: they are advanced by the caller, on the same
// answer, and a boot probe seeds them itself.
//
// The returned flags are for logging only — the advertisement is computed from
// this state on every read, so nothing has to be republished for a demotion to
// take effect.
//
// The three outcomes are deliberately asymmetric. A throttled probe advances the
// streak (the mint answered, but it served nobody); an OK probe clears the whole
// throttle history and re-admits immediately, with no recovery threshold; a
// failure is neither, so it leaves the streak alone rather than resetting it —
// a front that alternates 429 with a refusal has still served nobody, and
// letting a failure reset the streak would be a way to evade the escape hatch
// for ever. A failure has its own, stronger handling: it leaves the reachable
// set entirely after defaultFailureThreshold probes.
func (t *MintHealthTracker) applyThrottleAnswerLocked(mintURL string, outcome probeOutcome, wait time.Duration, now time.Time) (demoted, readmitted bool) {
	if wait > 0 {
		t.nextProbeAfter[mintURL] = now.Add(wait)
	} else {
		delete(t.nextProbeAfter, mintURL)
	}

	switch outcome {
	case probeThrottled:
		// Saturating at 255: the counter is a uint8 to mirror the reachability
		// counters, and a wrap would make a streak that is hours old look like a
		// fresh one.
		if t.consecutiveThrottles[mintURL] < math.MaxUint8 {
			t.consecutiveThrottles[mintURL]++
		}
		if t.throttleStreakStart[mintURL].IsZero() {
			t.throttleStreakStart[mintURL] = now
		}

		if t.persistentlyThrottled[mintURL] || t.persistentThrottleProbes == 0 {
			return false, false
		}
		if t.consecutiveThrottles[mintURL] < t.persistentThrottleProbes {
			return false, false
		}
		if !t.noSuccessSince(mintURL, t.throttleStreakStart[mintURL]) {
			return false, false
		}
		t.persistentlyThrottled[mintURL] = true
		return true, false

	case probeOK:
		t.consecutiveThrottles[mintURL] = 0
		t.throttleStreakStart[mintURL] = time.Time{}
		t.lastSuccess[mintURL] = now
		if t.persistentlyThrottled[mintURL] {
			t.persistentlyThrottled[mintURL] = false
			return false, true
		}
		return false, false

	default: // probeFailed
		return false, false
	}
}

// noSuccessSince reports whether the mint has served no successful probe since
// the given instant. The throttle streak is reset by every OK probe, so this
// holds by construction while a streak runs; it is checked explicitly so a
// future caller that records a success without resetting the streak cannot
// demote a mint that has just served us.
func (t *MintHealthTracker) noSuccessSince(mintURL string, since time.Time) bool {
	last := t.lastSuccess[mintURL]
	return last.IsZero() || last.Before(since)
}

// parseRetryAfter interprets a Retry-After header in either form RFC 7231
// allows: delta-seconds ("120") or an HTTP-date ("Wed, 21 Oct 2015 07:28:00
// GMT"), relative to now. A malformed, zero, negative or already-past value
// means "no wait" — never a negative one, and never an unbounded one: the result
// is clamped to the cap, because the header is untrusted input and a front
// answering "Retry-After: 86400" must not be able to silence a mint's probes for
// ever (the persistently-throttled state could then never clear).
func parseRetryAfter(value string, now time.Time, cap time.Duration) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}

	var wait time.Duration
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds <= 0 {
			return 0
		}
		wait = time.Duration(seconds) * time.Second
	} else if when, err := http.ParseTime(value); err == nil {
		wait = when.Sub(now)
		if wait <= 0 {
			return 0
		}
	} else {
		return 0
	}

	if wait > cap {
		wait = cap
	}
	return wait
}

// keysetsProbeResponse is the subset of the NUT-01 GET /v1/keysets response
// the health probe validates.
type keysetsProbeResponse struct {
	Keysets []json.RawMessage `json:"keysets"`
}

// probeMintOutcome probes the mint's keysets endpoint and classifies the answer,
// returning alongside it the wait the mint asked for when it answered 429 with a
// Retry-After (zero when it did not). A nil client means the tracker's own (see
// the constructor).
type mintInfoProbe struct {
	Nuts map[string]struct {
		Methods  []json.RawMessage `json:"methods"`
		Disabled bool              `json:"disabled"`
	} `json:"nuts"`
}

// closingReasonFromInfo classifies NUT-04/NUT-05 capability metadata from
// /v1/info. A missing nuts map or unparseable body is NOT closing (some mints
// return HTML error pages on /v1/info; keysets remains the reachability probe).
// An explicit disabled:true or an empty methods list for NUT-04 (mint) or
// NUT-05 (melt) means the mint cannot serve purchases/withdrawals and is
// treated as closing/sunset (Coinos returns exactly this shape).
func closingReasonFromInfo(data []byte) string {
	var info mintInfoProbe
	if err := json.Unmarshal(data, &info); err != nil || len(info.Nuts) == 0 {
		return ""
	}
	var reasons []string
	if n4, ok := info.Nuts["4"]; ok && (n4.Disabled || len(n4.Methods) == 0) {
		reasons = append(reasons, "invoice creation disabled (NUT-04)")
	}
	if n5, ok := info.Nuts["5"]; ok && (n5.Disabled || len(n5.Methods) == 0) {
		reasons = append(reasons, "Lightning withdrawals disabled (NUT-05)")
	}
	if len(reasons) > 0 {
		return "mint is closing: " + strings.Join(reasons, ", ")
	}
	return ""
}

func (t *MintHealthTracker) probeMintInfoClosing(base string, client *http.Client) string {
	infoURL := base + "/v1/info"
	resp, err := client.Get(infoURL)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return ""
	}
	return closingReasonFromInfo(body)
}

func (t *MintHealthTracker) probeMintOutcome(mintURL string, client *http.Client) (probeOutcome, time.Duration, string) {
	if client == nil {
		client = t.httpClient
	}
	base := strings.TrimRight(mintURL, "/")

	// Lifecycle capability check first: /v1/info's NUT-04/NUT-05 advertisement
	// tells us proactively that a mint is closing/sunset (Coinos disables both
	// while /v1/keysets still answers 200). Failures or non-JSON info pages are
	// ignored here; keysets remains the reachability authority below.
	if reason := t.probeMintInfoClosing(base, client); reason != "" {
		log.Printf("mint lifecycle probe: url=%s/v1/info reports %s", base, reason)
		return probeClosing, 0, reason
	}

	// Probe /v1/keysets, not /v1/info: a mint is only usable for payments if it
	// serves its active keysets, and some fronts answer /v1/info with a 2xx HTML
	// page (parked/hosted error pages), which a status-only check wrongly treats
	// as healthy — leading to advertised mints whose token swaps then fail.
	url := base + "/v1/keysets"

	start := time.Now()
	resp, err := client.Get(url)
	elapsed := time.Since(start)
	if err != nil {
		log.Printf("mint probe FAILED: url=%s elapsed=%s error=%v", url, elapsed, err)
		return probeFailed, 0, ""
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		// Busy, not broken: the mint answered, so it is up. It must not count
		// as a failure, or a flood against us becomes an outage for us. The
		// Retry-After is how the mint says how long it expects to be busy; it
		// is honoured on the probe path (see probeDue), clamped by
		// retryAfterCap so an untrusted value cannot silence the mint for ever.
		wait := parseRetryAfter(resp.Header.Get("Retry-After"), t.now(), t.retryAfterCap)
		log.Printf("mint probe: url=%s status=%d elapsed=%s outcome=throttled retry_after=%s (the mint is up and rate-limiting; not an outage)", url, resp.StatusCode, elapsed, wait)
		return probeThrottled, wait, ""
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("mint probe: url=%s status=%d elapsed=%s ok=false", url, resp.StatusCode, elapsed)
		return probeFailed, 0, ""
	}

	var body keysetsProbeResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || len(body.Keysets) == 0 {
		log.Printf("mint probe: url=%s status=%d elapsed=%s ok=false reason=invalid-or-empty-keysets err=%v", url, resp.StatusCode, elapsed, err)
		return probeFailed, 0, ""
	}

	log.Printf("mint probe: url=%s status=%d keysets=%d elapsed=%s ok=true", url, resp.StatusCode, len(body.Keysets), elapsed)
	return probeOK, 0, ""
}
