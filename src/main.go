package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/mining"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/cli"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/identity"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	merchant_types "github.com/OpenTollGate/tollgate-module-basic-go/src/merchant_types"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/upstream_detector"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/upstream_session_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/utils"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/valve"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/wireless_gateway_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/updatecheck"
	"github.com/nbd-wtf/go-nostr"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"
)

// Module-level logger with pre-configured module field
var mainLogger = logrus.WithField("module", "main")

var ipLimiters = make(map[string]*rate.Limiter)
var ipLimitersMu sync.Mutex

func getIPLimiter(ip string) *rate.Limiter {
	ipLimitersMu.Lock()
	defer ipLimitersMu.Unlock()
	limiter, exists := ipLimiters[ip]
	if !exists {
		rpm := 10
		if v := os.Getenv("TOLLGATE_RATE_LIMIT_RPM"); v != "" {
			if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
				rpm = parsed
			}
		}
		limiter = rate.NewLimiter(rate.Every(time.Minute/time.Duration(rpm)), rpm)
		ipLimiters[ip] = limiter
	}
	return limiter
}

func RateLimitMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The router's own loopback caller is exempt from the per-IP budget.
		//
		// WHY: registerAPIHandlers wires this middleware OUTSIDE requireStarted
		// (RateLimitMiddleware(CorsMiddleware(requireStarted(...)))), so the
		// limiter runs FIRST. The installer polls 127.0.0.1:2121 every 3 s
		// (~20 req/min) while it waits for the merchant, against a default
		// budget of 10 req/min — so the router used to rate-limit its own
		// localhost installer, which then read `429 {"error":"rate limit
		// exceeded"}` instead of the readable `503 {"code":"starting"}` refusal
		// from startup_gate.go, and reported a correct install as "Setup
		// failed" (2026-10-16 incident, tracked in #953).
		//
		// Exempting loopback fixes that at the narrowest possible point: no
		// route ordering changes and no real client's budget changes. The
		// starting refusal still wins for every other caller, because a
		// starting gate is a truth about the router, not a load-shedding
		// decision.
		//
		// The decision is made from the CONNECTION (isLocalRequest), never from
		// a header. The identity helpers nearby (getIP, sourceNetworkKey,
		// clientLimiterKey) deliberately read X-Real-Ip / X-Forwarded-For for a
		// loopback peer, because a proxy on the box forwards a real customer's
		// address that way. That is right for NAMING a client and wrong for
		// deciding trust: this router runs no reverse proxy in front of :2121
		// (the guest portal and every route here call the API directly), and
		// the packaging drops WAN-side callers at the firewall
		// (packaging/files/etc/nftables.d/30-backend-firewall.nft admits only
		// br-lan, br-private and lo). A loopback connection carrying a
		// forwarded header is therefore either a local process or a caller who
		// set the header itself, and a header a caller controls must never mint
		// an unlimited-rate bucket — the same trust boundary as #808's loopback
		// XFF finding. A LAN caller who cannot claim loopback still gets the
		// 429, which is what bounds them.
		if isLocalRequest(r) {
			next(w, r)
			return
		}
		ip := getIP(r)
		if !getIPLimiter(ip).Allow() {
			mainLogger.WithField("ip", ip).Warn("Rate limit exceeded")
			w.Header().Set("Retry-After", "6")
			http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}

// --- POST /ln-invoice backpressure -----------------------------------------
//
// POST /ln-invoice is unauthenticated, mutates durable state and makes a round
// trip to a mint, so a caller can make the router work (and make the mint answer
// 429) by looping it. GET /ln-invoice is the status poll a paying customer sits
// in front of, so the quota below is applied to the POST only: a limiter around
// the whole route would throttle a customer mid-payment on their own poll loop.

const (
	// The quote request struct is ~120 bytes on the wire; 8 KiB leaves room for
	// additive fields without letting a caller stream an arbitrary body (and so
	// an arbitrary allocation) into the router.
	maxLightningInvoiceBodyBytes = 8 << 10

	// Ceiling on a single invoice, in sats — roughly the largest plausible
	// purchase. It also bounds what reaches calculateAllotment's arithmetic.
	maxLightningInvoiceSats = 1_000_000

	// Stable refusal codes, additive to the status/error pair the shipped portal
	// already reads, so an operator can tell "we are being flooded" from "the
	// network is slow" without reading logs.
	codeQuoteRateLimited  = "quote-rate-limited"
	codeQuoteTableFull    = "quote-table-full"
	codeMintBusyLocal     = "mint-busy-local"
	codeMintRateLimited   = "mint-rate-limited"
	codeMintInvoiceFailed = "mint-invoice-failed"
	codeMintClosing       = "mint-closing"
	codeRequestTooLarge   = "request-too-large"
	codeAmountTooLarge    = "amount-too-large"

	// codeAccessGrantFailed is the refusal code for a purchase that was PAID and
	// whose access could not be applied to the enforcement layer. It is
	// deliberately distinct from every lookup/refusal code above: the customer's
	// money is gone in this state, so the answer must tell them not to pay again
	// rather than reading like a generic transient error.
	codeAccessGrantFailed = "access-grant-failed"

	// The MAC every route falls back to when the client cannot be identified.
	// It is not an identity and must never key a quota: two unresolvable clients
	// would share one bucket.
	sentinelMAC = "00:00:00:00:00:00"

	// Hard cap on each quota map. The keys are derived from the socket (see
	// clientLimiterKey), so an attacker cannot choose them freely, but a spoofed
	// MAC or a /64 full of addresses still must not grow the map without bound.
	quoteQuotaMaxKeys = 4096
)

// quoteQuotaLimits are the three POST layers: per client, per source network and
// global. The starting values come from the pre-release design and are all
// env-overridable, like the pre-existing TOLLGATE_RATE_LIMIT_RPM.
type quoteQuotaLimits struct {
	perClientRPM   int
	perClientBurst int
	perSourceRPM   int
	perSourceBurst int
	globalRPS      int
	globalBurst    int
}

func defaultQuoteQuotaLimits() quoteQuotaLimits {
	return quoteQuotaLimits{
		// One quote per purchase; six a minute allows a few legitimate retries
		// after an expired invoice.
		perClientRPM:   envIntOr("TOLLGATE_QUOTE_LIMIT_RPM", 6),
		perClientBurst: envIntOr("TOLLGATE_QUOTE_LIMIT_BURST", 3),
		// A NAT'd group of customers behind one address still works; a flood
		// from one address does not.
		perSourceRPM:   envIntOr("TOLLGATE_QUOTE_SOURCE_LIMIT_RPM", 20),
		perSourceBurst: envIntOr("TOLLGATE_QUOTE_SOURCE_BURST", 5),
		// The business is a toll booth, not a quote exchange: cap what the whole
		// router will do toward the mint, whatever the number of clients.
		globalRPS:   envIntOr("TOLLGATE_QUOTE_GLOBAL_RPS", 2),
		globalBurst: envIntOr("TOLLGATE_QUOTE_GLOBAL_BURST", 5),
	}
}

func envIntOr(name string, fallback int) int {
	v := os.Getenv(name)
	if v == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(v)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

// quoteQuotaEntry is one token bucket plus the last time its key was used, which
// is what makes eviction possible.
type quoteQuotaEntry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// quoteQuotaState holds the bounded bucket maps.
//
// A mutex-guarded map is the deliberate choice over sync.Map: at these rates (a
// handful of accepted POSTs per second, bounded by the global bucket) the
// critical section is a map lookup plus a token-bucket check — tens of
// nanoseconds — so contention is not measurable, while the single lock gives the
// atomic get-or-create-plus-eviction bookkeeping that sync.Map cannot. Nothing
// here is per-request allocation once a key is warm.
type quoteQuotaState struct {
	limits    quoteQuotaLimits
	mu        sync.Mutex
	perClient map[string]*quoteQuotaEntry
	perSource map[string]*quoteQuotaEntry
	global    *rate.Limiter
}

func newQuoteQuotaState(limits quoteQuotaLimits) *quoteQuotaState {
	return &quoteQuotaState{
		limits:    limits,
		perClient: make(map[string]*quoteQuotaEntry),
		perSource: make(map[string]*quoteQuotaEntry),
		global:    rate.NewLimiter(rate.Limit(limits.globalRPS), limits.globalBurst),
	}
}

// quoteQuotas is the process-wide quota state. It is a package variable so tests
// can point it at their own instance, the same seam shape as dhcpLeasePath.
var quoteQuotas = newQuoteQuotaState(defaultQuoteQuotaLimits())

// allowFrom consumes one token for key from bucket map m, creating the bucket on
// first use and evicting the least-recently-used key when the map is full.
func (s *quoteQuotaState) allowFrom(m map[string]*quoteQuotaEntry, key string, limit rate.Limit, burst int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := m[key]
	if !ok {
		if len(m) >= quoteQuotaMaxKeys {
			evictLeastRecentlyUsedQuotaEntry(m)
		}
		entry = &quoteQuotaEntry{limiter: rate.NewLimiter(limit, burst)}
		m[key] = entry
	}
	entry.lastSeen = time.Now()
	return entry.limiter.Allow()
}

func evictLeastRecentlyUsedQuotaEntry(m map[string]*quoteQuotaEntry) {
	evictOldestKey(m, func(entry *quoteQuotaEntry) time.Time { return entry.lastSeen })
}

// evictOldestKey drops the entry whose timestamp is the oldest, which is the LRU
// ordering both bounded maps in this file use: the quota buckets (last seen when
// the key last spent a token) and the refusal log (last seen when the key last
// logged a line). The scan is O(n) and only runs on an insert once the map is at
// its cap.
func evictOldestKey[V any](m map[string]V, lastSeen func(V) time.Time) {
	var oldestKey string
	var oldest time.Time
	for key, entry := range m {
		if seen := lastSeen(entry); oldestKey == "" || seen.Before(oldest) {
			oldestKey, oldest = key, seen
		}
	}
	delete(m, oldestKey)
}

// allow decides whether a quote-creation request may proceed, returning the
// Retry-After a refusal should advertise. clientKey is the caller's client
// identity, derived once by the middleware and passed in: the derivation reads
// the DHCP lease file and then the ARP table, and a refused request must not pay
// for that lookup twice.
//
// The layers are consumed innermost first: a request that fails the per-client
// bucket never touches the per-source or global bucket, so a flood from one
// client cannot drain the capacity an honest customer draws on, while the global
// bucket still bounds the total for a flood that arrives from many clients at
// once. (The trade is that a request refused by a later layer has already spent
// the earlier layers' tokens — negligible between a 6/min client bucket and a
// 2/s global bucket, and reserving-then-cancelling tokens buys nothing here.)
func (s *quoteQuotaState) allow(clientKey string, r *http.Request) (bool, int) {
	if !s.allowFrom(s.perClient, clientKey,
		rate.Every(time.Minute/time.Duration(s.limits.perClientRPM)), s.limits.perClientBurst) {
		return false, ceilSecondsPerToken(s.limits.perClientRPM, time.Minute)
	}

	if !s.allowFrom(s.perSource, sourceNetworkKey(r),
		rate.Every(time.Minute/time.Duration(s.limits.perSourceRPM)), s.limits.perSourceBurst) {
		return false, ceilSecondsPerToken(s.limits.perSourceRPM, time.Minute)
	}

	s.mu.Lock()
	globalAllowed := s.global.Allow()
	s.mu.Unlock()
	if !globalAllowed {
		return false, ceilSecondsPerToken(s.limits.globalRPS, time.Second)
	}

	return true, 0
}

// ceilSecondsPerToken is the Retry-After for a bucket that admits `count` tokens
// per `window`, rounded up so the advertised wait is never shorter than the wait.
func ceilSecondsPerToken(count int, window time.Duration) int {
	if count <= 0 {
		return 1
	}
	perToken := window / time.Duration(count)
	seconds := (perToken + time.Second - 1) / time.Second
	if seconds < 1 {
		seconds = 1
	}
	return int(seconds)
}

// clientLimiterKey derives the per-client quota key. It is resolved from the
// socket — the DHCP lease, then the ARP table, for the request's source address —
// and never from the request body or a query parameter, because the caller can
// assert any value there. An unresolvable client falls back to the source
// network, never to the sentinel MAC and never to an empty key (which every
// unidentified client would share).
func clientLimiterKey(r *http.Request) string {
	ip := getIP(r)
	if mac, err := getMacAddress(ip); err == nil {
		if normalized := merchant.NormalizeMACAddress(mac); normalized != "" && normalized != sentinelMAC {
			return "mac:" + normalized
		}
	}
	return sourceNetworkKey(r)
}

// clientLimiterKeyFn is the derivation the quota path calls. It is a variable
// only so a test can watch how many times one request derives the client key:
// the derivation reads the DHCP lease file and then the ARP table, and a refused
// request must not pay for that lookup twice. Same seam shape as dhcpLeasePath
// and quoteQuotas — production always leaves it at clientLimiterKey.
var clientLimiterKeyFn = clientLimiterKey

// sourceNetworkKey is the per-source bucket key: the exact address for IPv4 and
// the /64 prefix for IPv6, so a dual-stack LAN cannot mint a fresh bucket for
// every SLAAC address it holds.
func sourceNetworkKey(r *http.Request) string {
	ip := net.ParseIP(getIP(r))
	if ip == nil {
		return "ip:unknown"
	}
	if v4 := ip.To4(); v4 != nil {
		return "ip:" + v4.String()
	}
	return "ip:" + ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// quoteRefusalLog keeps the refusal log line to one per client key per window. A
// warning per refused request is a flood amplifier on the log path, and on a
// router `logread` is the operator's only view during exactly the incident the
// line is supposed to describe. Its map is bounded and LRU-evicted like the
// quota buckets above, so neither the map nor the suppression breaks under a
// flood that arrives from more identities than the cap.
type quoteRefusalLog struct {
	mu     sync.Mutex
	last   map[string]time.Time
	window time.Duration
	count  uint64
}

func (l *quoteRefusalLog) allow(key string) (bool, uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.count++
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	if l.window == 0 {
		l.window = 30 * time.Second
	}
	if _, ok := l.last[key]; !ok && len(l.last) >= quoteQuotaMaxKeys {
		// Evict the least recently seen identity, never the whole map: dropping
		// every key reset each other client's window, so a flood from more than
		// quoteQuotaMaxKeys identities re-enabled a log line per refused request
		// for all of them — the log amplification this limiter exists to stop.
		evictOldestKey(l.last, func(seen time.Time) time.Time { return seen })
	}
	if seen, ok := l.last[key]; ok && time.Since(seen) < l.window {
		return false, l.count
	}
	l.last[key] = time.Now()
	return true, l.count
}

var quoteRefusals quoteRefusalLog

// quoteCreateQuotaMiddleware applies the POST-only quota for quote creation.
func quoteCreateQuotaMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Derived once and reused for the refusal log line below. The key comes
		// from the socket (DHCP lease, then ARP table), and a flood of refused
		// requests is the last place to pay for that lookup twice.
		key := clientLimiterKeyFn(r)
		allowed, retryAfter := quoteQuotas.allow(key, r)
		if !allowed {
			if shouldLog, total := quoteRefusals.allow(key); shouldLog {
				mainLogger.WithFields(logrus.Fields{
					"client": key,
					"total":  total,
				}).Warn("ln-invoice quote creation refused: client over quota")
			}
			writeLightningRefusal(w, http.StatusTooManyRequests, codeQuoteRateLimited,
				"This TollGate is busy right now — please retry in a few seconds.", retryAfter)
			return
		}
		next(w, r)
	}
}

// writeLightningRefusal answers a `/ln-invoice` request with a refusal the shipped
// portal can still parse: the `status`/`error` pair it reads, as JSON, plus the
// additive `code` and `retry_after`.
func writeLightningRefusal(w http.ResponseWriter, status int, code, message string, retryAfter int) {
	w.Header().Set("Content-Type", "application/json")
	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(lightningInvoiceResponse{
		Status:     0,
		Error:      message,
		Code:       code,
		RetryAfter: retryAfter,
	})
}

// Global configuration variable
// Define configFile at a higher scope
var (
	configManager   *config_manager.ConfigManager
	mainConfig      *config_manager.Config
	installConfig   *config_manager.InstallConfig
	sharedConnector *wireless_gateway_manager.Connector
	sharedScanner   *wireless_gateway_manager.Scanner
)

var upstreamManager *wireless_gateway_manager.UpstreamManager

var tollgateDetailsString string

var (
	merchantProvider *merchantTypesProvider
)

var cliServer *cli.CLIServer

// updateChecker is the daemon's single release-channel checker. It is set once
// during startup and read by the CLI seam through updateStatusAdapter. Nothing
// else may construct one: two checkers would double the feed polling for no
// benefit and could report two different answers.
var updateChecker *updatecheck.Checker

// miningBackend is the optional, opt-in proof-of-work tariff / ehash
// settlement backend. It is nil when mining was never started; a disabled
// config still installs a no-op backend so nil is only a boot failure guard.
var miningBackend mining.Backend

// The money path. See startup_gate.go for why it is bound before the
// mint-dependent construction, and bootSequence for the order.
var (
	// apiListenAddr is a variable so the off-router test build (-tags testenv,
	// 000_test_env_testenv.go) can bind an ephemeral port instead of the
	// shipped one. Production never changes it.
	apiListenAddr = ":2121"

	apiListener   net.Listener
	apiHTTPServer *http.Server

	// apiServeErr carries a real serve failure — not the ErrServerClosed of a
	// deliberate shutdown — back to main(), which is where the process exits.
	apiServeErr = make(chan error, 1)
)

type merchantTypesProvider struct {
	inner *merchant.MutexMerchantProvider
}

func (p *merchantTypesProvider) GetMerchant() merchant_types.PaymentMerchant {
	return p.inner.GetMerchant()
}

func swapMerchant(newMerchant merchant_types.PaymentMerchant) {
	if mi, ok := newMerchant.(merchant.MerchantInterface); ok {
		merchantProvider.inner.SetMerchant(mi)
	} else {
		mainLogger.Error("swapMerchant: cannot convert PaymentMerchant to MerchantInterface")
	}
}

func registerReachableSetChangedCallback(m merchant.MerchantInterface) {
	m.SetOnReachableSetChanged(func() {
		mainLogger.Info("Reachable mint set changed — rebuilding merchant")
		current := merchantProvider.inner.GetMerchant()
		full, ok := current.(*merchant.Merchant)
		if !ok {
			return
		}
		reachableMints := full.GetMintHealthTracker().GetReachableMintConfigs()
		if len(reachableMints) > 0 {
			// A configured mint that was unreachable at boot may have
			// recovered — grow the wallet's accepted set so its tokens
			// are no longer rejected (#481).
			full.AdmitReachableMints()
			return
		}
		mainLogger.Warn("All mints unreachable — downgrading to degraded mode")
		if err := full.Shutdown(); err != nil {
			mainLogger.WithError(err).Error("Failed to shutdown merchant before downgrade")
		}
		deg := merchant.NewMerchantDegradedFromFull(configManager, full.GetMintHealthTracker())
		deg.OnUpgrade(func(upgraded merchant.MerchantInterface) {
			mainLogger.Info("Upgrading from degraded to full merchant after recovery")
			swapMerchant(upgraded)
			registerReachableSetChangedCallback(upgraded)
		})
		// The runtime downgrade must also wire the recovery trigger — the
		// onUpgrade consumer above fires only when the tracker's
		// first-reachable callback is registered; without this the service
		// stays degraded until manually restarted (#400).
		deg.WireRecoveryTrigger()
		// Arm the aggressive probe loop on the downgrade itself: recovery
		// otherwise waits for the next 5-minute proactive cycle (~13 min
		// stuck-degraded observed live); the aggressive loop fires the same
		// first-reachable callback within seconds of the mint returning
		// (#429).
		full.GetMintHealthTracker().ArmAggressiveRetry()
		swapMerchant(deg)
	})
}

// getTollgatePaths returns the configuration file paths based on the environment.
// If TOLLGATE_TEST_CONFIG_DIR is set, it uses paths within that directory for testing.
// Otherwise, it defaults to /etc/tollgate.
func getTollgatePaths() (configPath, installPath, identitiesPath string) {
	if testDir := os.Getenv("TOLLGATE_TEST_CONFIG_DIR"); testDir != "" {
		configPath = filepath.Join(testDir, "config.json")
		installPath = filepath.Join(testDir, "install.json")
		identitiesPath = filepath.Join(testDir, "identities.json")
		return
	}
	// Default paths for production
	configPath = "/etc/tollgate/config.json"
	installPath = "/etc/tollgate/install.json"
	identitiesPath = "/etc/tollgate/identities.json"
	return
}

// warnOwnerPayoutUnset makes an unconfigured revenue destination visible at
// every service start. Payout handling remains safe: while unset, the configured
// dev split receives the full payout rather than silently retaining it.
func warnOwnerPayoutUnset(cm *config_manager.ConfigManager) {
	identities := cm.GetIdentities()
	if identities == nil {
		mainLogger.Warn("OWNER PAYOUT REQUIRED: identities are unavailable; set the owner's Lightning address before accepting revenue")
		return
	}
	owner, err := identities.GetPublicIdentity("owner")
	if err != nil || strings.TrimSpace(owner.LightningAddress) == "" {
		mainLogger.Warn("OWNER PAYOUT REQUIRED: set the owner's Lightning address in the admin board; until then all payouts are redirected to the dev split")
	}
}

func InitializeGlobalLogger(logLevel string) {
	level, err := logrus.ParseLevel(strings.ToLower(logLevel))
	if err != nil {
		// Default to info level if parsing fails
		level = logrus.InfoLevel
		logrus.WithError(err).Warn("Failed to parse log level, defaulting to info")
	}

	logrus.SetLevel(level)

	// Set a consistent formatter for the entire application
	logrus.SetFormatter(&logrus.TextFormatter{
		FullTimestamp: true,
		ForceColors:   true,
	})

	logrus.WithField("log_level", level.String()).Info("Global logger initialized")
}

func init() {
	// --version must not depend on config state: answer before the
	// config manager init below, which is fatal on a broken config.
	if versionRequested(os.Args) {
		fmt.Printf("tollgate-wrt %s\n", cli.Version)
		os.Exit(0)
	}

	http.DefaultTransport = &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second,
		}).DialContext,
		DisableKeepAlives:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     false,
	}
	http.DefaultClient.Timeout = 30 * time.Second

	var err error

	configPath, installPath, identitiesPath := getTollgatePaths()

	configManager, err = config_manager.NewConfigManager(configPath, installPath, identitiesPath)
	if err != nil {
		logrus.WithError(err).Fatal("Failed to create config manager")
	}

	installConfig = configManager.GetInstallConfig()

	mainConfig = configManager.GetConfig()

	InitializeGlobalLogger(mainConfig.LogLevel)
	warnOwnerPayoutUnset(configManager)

	if mainConfig.RedirectURL != "" {
		delaySeconds := mainConfig.AuthDelaySeconds
		if delaySeconds <= 0 {
			delaySeconds = 8
		}
		valve.AuthDelay = time.Duration(delaySeconds) * time.Second
		mainLogger.WithFields(logrus.Fields{
			"redirect_url": mainConfig.RedirectURL,
			"auth_delay":   valve.AuthDelay,
			"auth_delay_source": func() string {
				if mainConfig.AuthDelaySeconds > 0 {
					return "config"
				}
				return "default"
			}(),
		}).Info("Post-payment redirect enabled, delaying auth for redirect chain")
	}

	sharedConnector = &wireless_gateway_manager.Connector{}
	if mainConfig != nil && mainConfig.UpstreamWifi.DHCPTimeoutSeconds > 0 {
		sharedConnector.DHCPTimeout = time.Duration(mainConfig.UpstreamWifi.DHCPTimeoutSeconds) * time.Second
	}
	// The vendor-IE discovery flag was declared in config but never read, so
	// the scan-side producer that identifies TollGates by their vendor element
	// could never fire. Wire it here so the flag has a consumer. The field
	// lives on the UpstreamWifi sub-struct, not on Config.
	vendorIEDiscovery := false
	if mainConfig != nil {
		vendorIEDiscovery = mainConfig.UpstreamWifi.VendorIEDiscovery
	}
	sharedScanner = wireless_gateway_manager.NewScanner(sharedConnector, vendorIEDiscovery)

	mainLogger.WithField("ip_randomized", installConfig.IPAddressRandomized).Info("Configuration loaded")

	if err := bootSequence(apiListenAddr, merchant.New); err != nil {
		mainLogger.WithError(err).Fatal("Failed to start TollGate")
	}

	mainLogger.Info("Startup complete: the payment API is serving the money path")
}

// merchantConstructor is the mint-dependent construction step of the boot
// sequence. It is a parameter rather than a direct call to merchant.New so the
// boot ORDER can be tested with a construction that blocks — the cold-boot
// shape startup_gate.go exists to fix.
type merchantConstructor func(*config_manager.ConfigManager) (merchant.MerchantInterface, error)

// bootSequence is the whole boot, in its required order:
//
//  1. everything that must NOT wait for a mint — the "starting" merchant
//     placeholder, the payment API bound and served, the upstream Wi-Fi
//     manager, and the CLI Unix socket;
//  2. the mint-dependent construction (merchant.New: mint probes then the
//     wallet load, which is unbounded per mint on a cold boot), after which the
//     constructed merchant goes behind the provider every consumer already
//     holds and the reachable-set callbacks the degraded -> full upgrade needs
//     are wired;
//  3. the gate opens, so mint-dependent requests stop being refused.
//
// Only the order changed. Every stage does what it did before, and an error out
// of either stage is fatal at the call site, exactly as it was.
func bootSequence(addr string, construct merchantConstructor) error {
	apiStartup.setStage(stageBindingAPI)

	// The placeholder is installed BEFORE the CLI server, which is handed this
	// same provider: the socket has to exist before the mint-dependent work, so
	// it cannot be handed a merchant that does not exist yet.
	merchantProvider = &merchantTypesProvider{inner: merchant.NewMutexMerchantProvider(startingMerchant{})}

	if err := bindAndServeAPI(addr); err != nil {
		return err
	}

	// No merchant dependency: this is the Wi-Fi side of the box, and it is what
	// the CLI's upstream commands read. Started here so the box is looking for
	// its uplink while the wallet is still loading instead of after.
	initUpstreamManager()

	// The CLI socket is bound and served here too. The operator's
	// `tollgate wallet balance` failed with ENOENT for the same minutes the API
	// was missing; the socket now exists before the mint-dependent work, and a
	// command that arrives during it gets an explicit "starting" answer from
	// the placeholder merchant instead of a missing socket.
	initCLIServer()

	apiStartup.setStage(stageConnectingMerchant)
	merchantInstance, err := construct(configManager)
	if err != nil {
		return fmt.Errorf("create merchant: %w", err)
	}
	installMerchant(merchantInstance)

	initUpstreamDetector()
	initMining()
	startPublishingScheduler(configManager)

	apiStartup.markReady()
	return nil
}

// bindAndServeAPI binds the payment API and starts serving it. From the moment
// net.Listen returns, a client can connect (the kernel completes the handshake
// into the backlog) and from the moment the goroutine below is scheduled it
// gets an explicit "starting" refusal rather than a hang. This is the sequence
// point the boot-race measurement reads.
func bindAndServeAPI(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("bind the payment API on %s: %w", addr, err)
	}
	apiListener = ln

	mux := http.NewServeMux()
	registerAPIHandlers(mux)
	apiHTTPServer = &http.Server{
		Addr:    addr,
		Handler: mux,
		// The timeouts the old ListenAndServe carried, unchanged.
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		if err := apiHTTPServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			apiServeErr <- err
		}
	}()

	mainLogger.WithFields(logrus.Fields{
		"addr":     ln.Addr().String(),
		"api_addr": addr,
	}).Info("Money path listening: the API is bound and serving; mint-dependent init is still in flight")
	return nil
}

// installMerchant puts the constructed merchant behind the provider every
// consumer already holds — the HTTP handlers read it per request, and the CLI
// server was handed the same pointer — and wires the callbacks the degraded ->
// full upgrade path needs. Nothing about that path changed: a degraded merchant
// still upgrades on the first reachable mint, exactly as before.
func installMerchant(merchantInstance merchant.MerchantInterface) {
	swapMerchant(merchantInstance)

	if deg, ok := merchantInstance.(*merchant.MerchantDegraded); ok {
		if deg.StorageIncompatible() {
			// #583: a jffs2-overlay box can never initialize the wallet, so
			// the historic banner ("will initialize when a mint becomes
			// reachable") is a false promise that sent operators hunting
			// the mints while every mint probed 200 OK.
			mainLogger.Error("Merchant started in degraded mode — wallet storage does not support shared mmap (jffs2 overlay?); the wallet cannot initialize on this filesystem until wallet.db moves to an mmap-capable filesystem (ext4/f2fs/ubifs), see README storage requirements (#583)")
		} else {
			// The remaining degraded class is either no-reachable-mints
			// (recovery = the first-reachable trigger, the historic
			// wording) or a wallet-init failure with mints reachable —
			// #1078's retry loop re-attempts on its own cadence, so the
			// promise is automatic recovery, not a mint transition.
			_, reason := deg.WalletDegradedInfo()
			if reason == "no reachable mints" {
				mainLogger.Warn("Merchant started in degraded mode — wallet will initialize when a mint becomes reachable")
			} else {
				mainLogger.Warnf("Merchant started in degraded mode (%s) — wallet initialization is retried automatically until it succeeds", reason)
			}
		}
		// WireStartupDegraded registers the upgrade consumer AND the recovery
		// trigger as one pair (#10). Doing only the first left the tracker's
		// onFirstReachable nil, so the service stayed degraded forever even
		// after the mint returned.
		deg.WireStartupDegraded(func(full merchant.MerchantInterface) {
			mainLogger.Info("Upgrading from degraded to full merchant")
			swapMerchant(full)
			registerReachableSetChangedCallback(full)
		})
	} else {
		registerReachableSetChangedCallback(merchantInstance)
	}
}

// bondConfigJSON re-serialises the managed mptcp_bonding section into the JSON
// the mptcp_bonding module parses.
//
// The two packages are separate Go modules and neither imports the other's
// types, so the boundary is the JSON shape -- which is also the on-disk shape,
// so there is no second schema to drift. Marshalling the typed struct (rather
// than reading the file) means the section the operator set through
// `tollgate config` is exactly what the bond sees.
//
// On a node with no bond, the section marshals to {} and LoadConfig returns a
// disabled bond.
func bondConfigJSON() []byte {
	cfg := configManager.GetConfig()
	if cfg == nil {
		return nil
	}
	blob, err := json.Marshal(cfg.MPTCPBonding)
	if err != nil {
		// Callers treat an error from LoadConfig as "bond disabled"; return the
		// raw error path by handing back an unparseable token so it is logged,
		// not silently ignored.
		return []byte(`{"__marshal_error__":true}`)
	}
	return blob
}

// miningCreditSink adapts the merchant's configured metric (bytes or
// milliseconds) to the mining package's SessionCreditor seam. It resolves the
// merchant per call so a degraded -> full upgrade becomes usable without
// restarting the mining listener.
type miningCreditSink struct{}

func (miningCreditSink) CreditSession(macAddress string, bytes, millis uint64) error {
	if merchantProvider == nil {
		return errors.New("merchant provider not initialized")
	}
	m := merchantProvider.inner.GetMerchant()
	if m == nil {
		return errors.New("merchant not available")
	}
	creditor, ok := m.(interface {
		GrantMiningCredit(macAddress string, bytes, millis uint64) error
	})
	if !ok {
		return errors.New("merchant does not support mining credit")
	}
	return creditor.GrantMiningCredit(macAddress, bytes, millis)
}

// initMining starts the opt-in mining backend when config.mining.enabled is
// true. A disabled config (the default) starts a no-op backend. An enabled
// config that fails validation or cannot bind/connect is logged and leaves the
// rest of TollGate fully running: mining is an optional tariff, never a
// startup dependency.
func initMining() {
	if configManager == nil {
		return
	}
	cfg := configManager.GetConfig()
	if cfg == nil {
		return
	}
	backend, err := mining.NewBackend(cfg.Mining, mining.Options{
		Creditor: miningCreditSink{},
		Resolver: mining.DefaultMACResolver,
	})
	if err != nil {
		mainLogger.WithError(err).Error("Mining configuration invalid; mining backend not started")
		return
	}
	if err := backend.Start(context.Background()); err != nil {
		mainLogger.WithError(err).Error("Failed to start mining backend; continuing without mining")
		return
	}
	miningBackend = backend
	if cfg.Mining.Enabled {
		mainLogger.WithFields(logrus.Fields{
			"backend": cfg.Mining.Backend,
			"port":    cfg.Mining.ListenPort,
		}).Info("Mining backend started")
	}
}

func initUpstreamDetector() {
	upstreamDetectorInstance, err := upstream_detector.NewUpstreamDetector(configManager)
	if err != nil {
		mainLogger.WithError(err).Fatal("Failed to create upstream detector instance")
	}

	usmInstance, err := upstream_session_manager.NewUpstreamSessionManager(configManager, merchantProvider)
	if err != nil {
		mainLogger.WithError(err).Fatal("Failed to create upstream session manager instance")
	}
	upstreamDetectorInstance.SetUpstreamSessionManager(usmInstance)
	if concrete, ok := usmInstance.(*upstream_session_manager.UpstreamSessionManager); ok && cliServer != nil {
		cliServer.SetPeeringStatusProvider(peeringStatusAdapter{usm: concrete})
	}

	// MPTCP bond (optional). When the config enables it, the detector's
	// interface events drive the bond's endpoint reconciliation. A clean
	// disable (section absent or enabled=false) flushes any kernel endpoints
	// a previous enabled boot left behind (#974: disable used to leave
	// orphans). A malformed section changes nothing and is logged loudly.
	bondApplier := func(name string, arg ...string) error {
		return exec.Command(name, arg...).Run()
	}
	applyBondConfig(bondConfigJSON(), bondApplier, upstreamDetectorInstance.SetBondReconciler, logrusBondLogger{mainLogger})
	startBondHealthScheduler(bondConfigJSON(), bondApplier, logrusBondLogger{mainLogger})

	go func() {
		err := upstreamDetectorInstance.Start()
		if err != nil {
			mainLogger.WithError(err).Error("Error starting upstream detector")
		}
	}()

	mainLogger.Info("UpstreamDetector module initialized with upstream session manager and monitoring network changes")
}

func initUpstreamManager() {
	upstreamConfig := wireless_gateway_manager.DefaultUpstreamManagerConfig()

	cfg := configManager.GetConfig()
	if cfg != nil && cfg.UpstreamWifi.ScanIntervalSeconds > 0 {
		upstreamConfig = wireless_gateway_manager.UpstreamManagerConfig{
			ScanInterval:           time.Duration(cfg.UpstreamWifi.ScanIntervalSeconds) * time.Second,
			FastCheck:              time.Duration(cfg.UpstreamWifi.FastCheckSeconds) * time.Second,
			LostThreshold:          cfg.UpstreamWifi.LostThreshold,
			HysteresisDB:           cfg.UpstreamWifi.HysteresisDB,
			SignalFloor:            cfg.UpstreamWifi.SignalFloor,
			BlacklistTTL:           time.Duration(cfg.UpstreamWifi.BlacklistTTLMinutes) * time.Minute,
			EmergencyPenalty:       cfg.UpstreamWifi.EmergencyPenalty,
			MaxConsecutiveFailures: cfg.UpstreamWifi.MaxConsecutiveFailures,
			SwitchCooldown:         time.Duration(cfg.UpstreamWifi.SwitchCooldownMinutes) * time.Minute,
			StartupGracePeriod:     time.Duration(cfg.UpstreamWifi.StartupGraceSeconds) * time.Second,
			PostSwitchWait:         time.Duration(cfg.UpstreamWifi.PostSwitchWaitSeconds) * time.Second,
		}
	}

	resellerChecker := &resellerModeAdapter{cm: configManager}

	upstreamManager = wireless_gateway_manager.NewUpstreamManager(sharedConnector, sharedScanner, resellerChecker, upstreamConfig)
	upstreamManager.SetAPHealthMonitor(wireless_gateway_manager.NewAPHealthMonitor(wireless_gateway_manager.DefaultAPHealthConfig()))

	go func() {
		upstreamManager.Start(context.Background())
	}()

	startVendorIEEmitter(configManager, sharedConnector, vendorIEEmitInterval)

	mainLogger.Info("Upstream WiFi manager initialized")
}

type resellerModeAdapter struct {
	cm *config_manager.ConfigManager
}

func (r *resellerModeAdapter) IsResellerModeActive() bool {
	if r.cm == nil {
		return false
	}
	cfg := r.cm.GetConfig()
	return cfg != nil && cfg.ResellerMode
}

type peeringStatusAdapter struct {
	usm *upstream_session_manager.UpstreamSessionManager
}

func (a peeringStatusAdapter) PeeringStatus() []cli.PeeringSession {
	if a.usm == nil {
		return nil
	}
	statuses := a.usm.PeeringStatus()
	result := make([]cli.PeeringSession, 0, len(statuses))
	for _, s := range statuses {
		result = append(result, cli.PeeringSession{
			GatewayIP:       s.GatewayIP,
			InterfaceName:   s.InterfaceName,
			Pubkey:          s.Pubkey,
			MintURL:         s.MintURL,
			Metric:          s.Metric,
			PricePerStep:    s.PricePerStep,
			PriceUnit:       s.PriceUnit,
			StepSize:        s.StepSize,
			TotalAllotment:  s.TotalAllotment,
			TotalSpentSats:  s.TotalSpent,
			Usage:           s.Usage,
			Remaining:       s.Remaining,
			Status:          s.Status,
			BootstrapPhase:  s.BootstrapPhase,
			BootstrapActive: s.BootstrapActive,
		})
	}
	return result
}

func initCLIServer() {
	cliServer = cli.NewCLIServer(configManager, merchantProvider.inner, sharedConnector, sharedScanner, upstreamManager)

	// Start the update checker before the socket is bound, so the very first
	// `tollgate version` a customer or the board makes already has a cached
	// answer to report. The checker never blocks startup: Start() returns
	// immediately and the first fetch runs in the background after
	// InitialDelay.
	startUpdateChecker()

	err := cliServer.Start()
	if err != nil {
		mainLogger.WithError(err).Error("Failed to start CLI server")
		return
	}

	mainLogger.Info("CLI server initialized and listening on Unix socket")
}

// startUpdateChecker wires the release-channel checker to the daemon and the
// CLI seam. It is deliberately separate from initCLIServer's socket work so a
// failure here can never keep the operator's socket from coming up.
//
// The checker is READ-ONLY by construction: it fetches a feed, compares, and
// caches the answer in memory. It never installs, upgrades, restarts or
// persists anything, which is what keeps it outside the fund-safety and
// crash-consistency rules that govern everything else in this daemon.
func startUpdateChecker() {
	checker := updatecheck.NewChecker(updatecheck.Options{
		// The installed version is read through the same accessor the version
		// command reports, so the two can never disagree about what is running.
		Current: func() string { return cli.Version },
		// The channel is read per check rather than captured, so switching it in
		// settings takes effect on the next tick without a daemon restart.
		Channel: func() string {
			if configManager == nil || configManager.GetConfig() == nil {
				return updatecheck.ChannelStable
			}
			return configManager.GetConfig().UpdateChannel()
		},
		Fetch: func(ctx context.Context, channel string) (string, error) {
			return updatecheck.NewFetcher(nil, "").LatestReleaseTag(ctx, channel)
		},
		InitialDelay: updatecheck.DefaultInitialDelay,
	})

	updateChecker = checker
	if cliServer != nil {
		cliServer.SetUpdateStatusProvider(updateStatusAdapter{checker: checker})
	}
	checker.Start(context.Background())
}

// Lookup sources for getMacAddress, as package-level vars rather than string
// literals so unit tests running off-router (no dnsmasq lease file, no kernel
// ARP table) can point the resolver at a fixture and exercise the real
// resolution path. Production never reassigns them; nothing else reads them.
// Do not "simplify" these back to literals: /balance's session-bearing branch —
// the body a paying customer gets — is only reachable in a unit test through
// this seam (see TestBalanceEndpointLiveSessionReportsUsage).
var (
	dhcpLeasePath     = "/tmp/dhcp.leases"
	arpTablePath      = "/proc/net/arp"
	neighborTablePath = "/proc/net/icmp6_neighbors"
	// neighborSource is overridable in tests; production shells out to ip -6 neigh.
	neighborSource func() ([]byte, error)
)

// sentinelMACAddress is the all-zero address dnsmasq and the kernel ARP table
// use to mean "no address at all". Every route that could not resolve a client
// used to substitute it and carry on, which collapsed all unidentifiable
// clients into ONE shared identity — a shared session record, byte meter,
// lightning quote and open gate — and, on POST / and POST /ln-invoice, charged
// a customer for a device that does not exist. It is never an identity.
const sentinelMACAddress = "00:00:00:00:00:00"

// errDeviceUnresolvedCode is the machine-readable refusal code for a request
// that needs an identity and cannot get one. It is additive next to the
// `status`/`error` pair every portal already parses, so the pinned portal can
// show the message and the operator can distinguish "we could not identify your
// device" from "the mint is down" in the logs and in a bug report.
const errDeviceUnresolvedCode = "device-unresolved"

// deviceUnresolvedMessage is what a customer who cannot be identified is told.
// It is actionable on the device the customer is holding, which is the only
// place the problem can be fixed.
const deviceUnresolvedMessage = "We could not identify your device on the network. Reconnect to the TollGate Wi-Fi and try again."

// isUnknownMAC reports whether mac carries no usable client identity: the empty
// string (the lookup failed) or the all-zero sentinel. Callers that need an
// identity must refuse the request; callers that only echo an identity must
// answer an empty one.
func isUnknownMAC(mac string) bool {
	normalized := merchant.NormalizeMACAddress(mac)
	return normalized == "" || normalized == sentinelMACAddress
}

// errDeviceUnresolved is returned when a request that needs to know which client
// is asking cannot be attributed: the source IP is in neither the DHCP lease
// file nor the kernel ARP table, or the address found there is "no address".
var errDeviceUnresolved = errors.New(errDeviceUnresolvedCode)

// clientMACFromSocket resolves the requesting client's MAC address from the
// request's source IP — the one input a client cannot choose — through the
// dnsmasq lease file and the kernel ARP table, and returns it canonicalised.
//
// It ignores every client-supplied value on purpose: the `mac` query parameter,
// the `mac` field of the POST /ln-invoice body, and any other claim that is not
// derived from the socket. A MAC is visible to anyone on the air and any client
// can put any value in a query string, so honouring one let a client name
// another device's identity — its session, its byte meter, its lightning quote —
// and let the portal cache a stale value across a MAC rotation (the portal reads
// its address once per page load from /whoami and then echoes it back on the
// Lightning lane; that lane has been observed sending `?mac=00:00:00:00:00:00`,
// which now has no effect at all).
//
// The client's claim is not logged, deliberately: it is attacker-controlled
// text, and echoing it into the log would hand a flood a cheap log-amplification
// primitive on a router whose log is read over a slow console.
func clientMACFromSocket(r *http.Request) (string, error) {
	ip := getIP(r)

	mac, err := getMacAddress(ip)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errDeviceUnresolved, err)
	}

	mac = merchant.NormalizeMACAddress(mac)
	if isUnknownMAC(mac) {
		return "", fmt.Errorf("%w: %s resolved to %q", errDeviceUnresolved, ip, mac)
	}

	return mac, nil
}

// --- the client-identity contract, in one place ---------------------------
//
// Every client-scoped endpoint of this API answers for, and acts on, the client
// at the other end of the socket. A MAC address in a query string or in a
// request body is a caller's *claim* about itself: it is accepted for wire
// compatibility with the shipped portal (whose Lightning lane sends back the
// value it read from /whoami) and it NEVER decides which session, quote, byte
// meter or gate a request touches.
//
// "Ignored" must not mean "silently ignored". A tool that posts a token "for" a
// MAC it is not itself using used to get a false negative — "the gate never
// opened", with nothing on the wire to explain it — because the grant went to
// the socket. So every client-scoped response names the identity the module
// actually used, and, when the caller asserted a different address, the claim it
// did not honour:
//
//	X-TollGate-Client-MAC:         the socket-resolved, canonical address
//	X-TollGate-Mac-Claim-Ignored:  the asserted address that was NOT honoured
//
// Both are additive (no body field or existing header changes shape), both are
// exposed through CORS so a portal or harness page on :2050/:2051 can read them
// (see CorsMiddleware), and both are set by the single entry point every
// client-scoped route uses, clientIdentity, so the contract cannot be honoured
// on one route and quietly forgotten on the next.
//
// To learn which device a purchase was granted to, read the session event's
// `device-identifier` tag (kind 1022) or this header, and compare it with your
// own socket address — do not compare it with a `mac` you sent.
const (
	headerClientMAC       = "X-TollGate-Client-MAC"
	headerMacClaimIgnored = "X-TollGate-Mac-Claim-Ignored"
)

// claimedMACQuery returns the `mac` query parameter as a canonical address, or
// "" when the caller asserted nothing.
func claimedMACQuery(r *http.Request) string {
	return merchant.NormalizeMACAddress(r.URL.Query().Get("mac"))
}

// reportClientIdentity records, on the response, which client the request was
// answered for and whether a claim the caller made was ignored. It must run
// before anything writes a status line.
func reportClientIdentity(w http.ResponseWriter, r *http.Request, resolvedMAC, bodyClaim string) {
	if resolvedMAC != "" {
		w.Header().Set(headerClientMAC, resolvedMAC)
	}

	// A claim that names the address the socket already resolved to is not an
	// ignored claim: the caller is simply echoing /whoami correctly, which is
	// what the shipped portal does.
	for _, asserted := range []string{claimedMACQuery(r), merchant.NormalizeMACAddress(bodyClaim)} {
		if asserted != "" && asserted != resolvedMAC {
			w.Header().Set(headerMacClaimIgnored, asserted)
			return
		}
	}
}

// clientIdentity is the one entry point every identity-bearing route uses: it
// resolves the client from the socket (clientMACFromSocket) and records the
// answer on the response. bodyClaim is the `mac` field of a JSON request body,
// when the route has one; it is reported as ignored and never used.
func clientIdentity(w http.ResponseWriter, r *http.Request, bodyClaim string) (string, error) {
	mac, err := clientMACFromSocket(r)
	reportClientIdentity(w, r, mac, bodyClaim)
	return mac, err
}

func getMacAddress(ipAddress string) (string, error) {
	if net.ParseIP(ipAddress) == nil {
		return "", fmt.Errorf("invalid IP address: %s", ipAddress)
	}
	ipLower := strings.ToLower(strings.TrimSpace(ipAddress))

	// Primary source: dnsmasq lease file — authoritative for DHCP clients.
	// Format per line: <timestamp> <mac> <ip> <hostname> <clientid>
	// Match case-insensitively so IPv6 hextets compare regardless of casing.
	data, err := os.ReadFile(dhcpLeasePath)
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 3 && strings.ToLower(fields[2]) == ipLower {
				return strings.TrimSpace(fields[1]), nil
			}
		}
	}

	// Fallback: kernel ARP table — catches static-IP clients and survives
	// dnsmasq restarts. In-memory entries expire after a few minutes of
	// inactivity, so this is not a replacement for the lease file.
	// Format per line: <ip> <hwtype> <flags> <mac> <mask> <device>
	arpData, err := os.ReadFile(arpTablePath)
	if err == nil {
		for _, line := range strings.Split(string(arpData), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 4 && strings.ToLower(fields[0]) == ipLower && fields[3] != "00:00:00:00:00:00" {
				return strings.TrimSpace(fields[3]), nil
			}
		}
	}

	// Fallback for IPv6 payers: the kernel neighbor table. /proc/net/arp is
	// IPv4-only, so an IPv6 source address (FIPS-mesh ULA, dual-stack LAN
	// clients) could NEVER resolve a MAC here — the request was refused with
	// device-unresolved even though the kernel knew the peer perfectly well.
	// Read via `ip -6 neigh show` for portability; the procfs neighbor file
	// name differs across kernels.
	nsrc := neighborSource
	if nsrc == nil {
		nsrc = func() ([]byte, error) { return exec.Command("ip", "-6", "neigh", "show").Output() }
	}
	if out, err := nsrc(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			// <addr> dev <dev> lladdr <mac> <state>
			if len(fields) >= 4 && strings.ToLower(fields[0]) == ipLower {
				if i := indexOf(fields, "lladdr"); i >= 0 && i+1 < len(fields) && fields[i+1] != sentinelMACAddress {
					return strings.TrimSpace(fields[i+1]), nil
				}
			}
		}
	}

	return "", fmt.Errorf("no MAC found for %s in DHCP leases or ARP table", ipAddress)
}

// indexOf returns the position of s in fields, or -1.
func indexOf(fields []string, s string) int {
	for i, f := range fields {
		if f == s {
			return i
		}
	}
	return -1
}

// CORS middleware to handle Cross-Origin Resource Sharing
func CorsMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithFields(logrus.Fields{
			"method":      r.Method,
			"remote_addr": r.RemoteAddr,
		}).Debug("CORS middleware processing request")

		// CORS policy (security): mirrors the Rust module's cors_response —
		// echo the Origin only for local/private or same-host origins (the
		// router's own portal is cross-origin once served from uhttpd :2051).
		// Never a wildcard: this API is LAN-firewall-protected, not
		// credential-protected, so "*" would let any website read responses
		// from a browser on the TollGate network (OWASP).
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		// Expose the identity headers reportClientIdentity sets on every
		// client-scoped response. Cross-origin reads are denied by default, and
		// the portal (:2050/:2051) and any harness page are cross-origin to this
		// API — without this, "which client was this answered for?" and "was the
		// MAC I sent honoured?" would be readable by curl only, which is how a
		// tool ends up believing a `?mac=` it sent decided the purchase.
		w.Header().Set("Access-Control-Expose-Headers",
			headerClientMAC+", "+headerMacClaimIgnored+", Retry-After")
		origin := r.Header.Get("Origin")
		if origin != "" && origin != "null" && (isLocalOrigin(origin) || isSameHost(origin, r.Host)) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			// Cache-safe: the echo decision varies per Origin (MDN).
			w.Header().Add("Vary", "Origin")
		}

		// Handle preflight OPTIONS requests
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		// Call the next handler
		next(w, r)
	}
}

func handler(w http.ResponseWriter, r *http.Request) {
	// The portal calls this once per page load to learn which device it is
	// looking at. The answer comes from the socket, never from a `mac` parameter
	// the caller supplied (see clientIdentity).
	mac, err := clientIdentity(w, r, "")
	if err != nil {
		// Not fatal here: /whoami is an echo of the caller's own address, not a
		// request that needs one (the money routes refuse an unidentified
		// client). Answer an empty mac instead of returning 500 — and never the
		// sentinel, which publishes 00:00:00:00:00:00 as if it were an identity.
		mainLogger.WithError(err).Warn("MAC address lookup failed for /whoami; answering an empty mac")
		mac = ""
	}

	mainLogger.WithField("mac", mac).Debug("MAC address resolved")
	fmt.Fprint(w, "mac=", mac)
}

// handleOwnerPayoutStatus exposes only whether the operator has configured a
// payout destination. The guest portal uses this to explain the temporary dev
// split; it never learns the operator's Lightning address.
func handleOwnerPayoutStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	set := false
	if configManager != nil {
		identities := configManager.GetIdentities()
		set = identities != nil && identities.OwnerLightningSet()
	}
	_ = json.NewEncoder(w).Encode(map[string]bool{"owner_lightning_set": set})
}

func handleDetails(w http.ResponseWriter, r *http.Request) {
	// The advertisement is a JSON-encoded kind-10021 Nostr event, and the
	// reseller clients that probe this endpoint negotiate on Content-Type —
	// without an explicit header Go sniffs the body and answers
	// `text/plain; charset=utf-8`, which strict r2r clients warn about on
	// every probe cycle (#628).
	//
	// The suffix-less spelling is chosen, not required: our own prober
	// (tollgate_prober) now compares the parsed media type, so adding a
	// `; charset=utf-8` here would not re-arm the warning.
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, merchantProvider.inner.GetMerchant().GetAdvertisement())
}

// NUT #00: `cashu` is the Cashu token prefix. `[version]` is a single `base64_urlsafe` character to denote the token format version.

// handleRootPost handles POST requests to the root endpoint
func extractCashuToken(body []byte) (token string, event *nostr.Event) {
	var ev nostr.Event
	err := json.Unmarshal(body, &ev)
	if err == nil && ev.Kind == 21000 {
		for _, tag := range ev.Tags {
			if len(tag) >= 2 && tag[0] == "payment" {
				return tag[1], &ev
			}
		}
		return "", &ev
	}
	return strings.TrimSpace(string(body)), nil
}

// NUT #00: Serialized tokens have a Cashu token prefix, a versioning flag, and the token.
func HandleRootPost(w http.ResponseWriter, r *http.Request) {
	// Log the request details
	mainLogger.WithFields(logrus.Fields{
		"method":      r.Method,
		"remote_addr": r.RemoteAddr,
	}).Info("Received handleRootPost request")
	// Only process POST requests
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	contentType := r.Header.Get("Content-Type")
	if contentType != "text/plain" && contentType != "application/json" && contentType != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnsupportedMediaType)
		json.NewEncoder(w).Encode(map[string]string{"error": "Unsupported Media Type"})
		return
	}

	// Get the client's identity from the socket. A `mac` query parameter is not
	// consulted: its value is the caller's claim about itself, and on this route
	// it decides which device the grant is applied to. The claim is reported back
	// as ignored (see reportClientIdentity) so a harness posting a token "for" a
	// MAC it is not itself using learns why the grant went elsewhere instead of
	// reading it as "the gate never opened".
	//
	// This is the money path, where a wrong identity cannot be recovered: the
	// token is received before the gate is opened, so a request that names
	// 00:00:00:00:00:00 — or that cannot be resolved at all — would consume the
	// customer's value and grant nothing (the rollback happens after Receive).
	// Refuse BEFORE the token is read, with a distinct code the portal can show.
	macAddress, err := clientIdentity(w, r, "")
	if err != nil {
		mainLogger.WithError(err).WithField("remote_addr", r.RemoteAddr).
			Warn("Payment refused: the client has no resolvable identity")
		sendNoticeResponse(w, merchantProvider.inner.GetMerchant(), http.StatusBadRequest, "error", errDeviceUnresolvedCode,
			deviceUnresolvedMessage, "")
		return
	}

	// Read the request body (capped at 1MB to prevent resource exhaustion)
	defer r.Body.Close()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		mainLogger.WithError(err).Error("Request body read failed")
		sendNoticeResponse(w, merchantProvider.inner.GetMerchant(), http.StatusBadRequest, "error", "invalid-request",
			"Invalid request", "")
		return
	}

	// The body IS the bearer instrument on this route: extractCashuToken returns
	// it verbatim unless it is a kind-21000 event, so a log line carrying it is a
	// spendable token — and debug is the level an operator turns on precisely when
	// a payment needs diagnosing, i.e. when the log gets copied into a bug report.
	// Log the length and a salted fingerprint instead: enough to follow one
	// payment through the log and match it against what the customer reports,
	// useless to anyone reading the log.
	mainLogger.WithFields(logrus.Fields{
		"body_len": len(body),
		"body_sha": utils.TokenFingerprint(string(body)),
	}).Debug("Received POST request")

	cashuToken, nostrEvent := extractCashuToken(body)

	if nostrEvent != nil {
		mainLogger.WithFields(logrus.Fields{
			"event_id":   nostrEvent.ID,
			"created_at": nostrEvent.CreatedAt,
			"kind":       nostrEvent.Kind,
			"pubkey":     nostrEvent.PubKey,
		}).Info("Parsed nostr event (signature not validated)")

		if cashuToken == "" {
			mainLogger.Error("No payment tag found in event")
			sendNoticeResponse(w, merchantProvider.inner.GetMerchant(), http.StatusBadRequest, "error", "invalid-event",
				"No payment tag found in event", "")
			return
		}
	} else {
		mainLogger.Info("Treating request as plain Cashu token string")
	}

	// Process payment with cashu token and MAC address
	responseEvent, err := merchantProvider.inner.GetMerchant().PurchaseSession(cashuToken, macAddress)

	// Set response headers
	w.Header().Set("Content-Type", "application/json")

	if err != nil {
		mainLogger.WithError(err).Error("Payment processing failed")
		sendNoticeResponse(w, merchantProvider.inner.GetMerchant(), http.StatusInternalServerError, "error", "internal-error",
			"Payment processing failed", "")
		return
	}

	// Check if the response is a notice event (kind 21023) or session event (kind 1022)
	if responseEvent.Kind == 21023 {
		// It's a notice event (error case), return with appropriate status
		w.WriteHeader(http.StatusBadRequest)
		err = json.NewEncoder(w).Encode(responseEvent)
	} else {
		// It's a session event (success case), return with OK status
		w.WriteHeader(http.StatusOK)
		err = json.NewEncoder(w).Encode(responseEvent)
	}

	if err != nil {
		mainLogger.WithError(err).Error("Error encoding session response")
	}

}

// sendNoticeResponse creates and sends a notice event response
func sendNoticeResponse(w http.ResponseWriter, m merchant.MerchantInterface, statusCode int, level, code, message, customerPubkey string) {
	noticeEvent, err := m.CreateNoticeEvent(level, code, message, customerPubkey)
	if err != nil {
		mainLogger.WithError(err).Error("Error creating notice event")
		// The body below is JSON, so it must be labelled as JSON on this path
		// too — without the header net/http content-sniffs the object into
		// text/plain and a client that trusts the label cannot parse it (#628).
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": "Internal server error"})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	json.NewEncoder(w).Encode(noticeEvent)
}

// handleRoot routes requests based on method
func HandleUsage(w http.ResponseWriter, r *http.Request) {
	// Same identity contract as every other client-scoped route: the client is
	// the one at the other end of the socket. A `mac` parameter is a claim, and
	// it is reported back as ignored rather than silently dropped — this route
	// used to resolve the address raw (no canonical form, no sentinel refusal),
	// so it was the one place the contract could drift without any test noticing.
	macAddress, err := clientIdentity(w, r, "")
	if err != nil {
		mainLogger.WithError(err).Error("Error getting MAC address for /usage")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "-1/-1")
		return
	}
	usageStr, err := merchantProvider.inner.GetMerchant().GetUsage(macAddress)
	if err != nil {
		mainLogger.WithFields(logrus.Fields{
			"mac":   macAddress,
			"error": err,
		}).Error("Error getting usage")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "-1/-1")
		return
	}
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, usageStr)
}

func HandleRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		HandleRootPost(w, r)
	} else {
		handleDetails(w, r)
	}
}

type lightningInvoiceRequest struct {
	Amount  uint64 `json:"amount"`
	MintURL string `json:"mint_url"`
	Mint    string `json:"mint"`
	// Mac is accepted for wire compatibility with the pinned portal, which sends
	// the address it read from /whoami, and is deliberately ignored: identity is
	// resolved from the socket (clientMACFromSocket). The field is kept so the
	// request still decodes and so the intent is visible to the next reader —
	// removing it would silently make the same behaviour look accidental.
	Mac string `json:"mac"`
}

type lightningInvoiceResponse struct {
	Status        int    `json:"status"`
	Quote         string `json:"quote"`
	Invoice       string `json:"invoice,omitempty"`
	MintURL       string `json:"mint_url"`
	Amount        uint64 `json:"amount"`
	Expiry        uint64 `json:"expiry,omitempty"`
	State         string `json:"state"`
	AccessGranted bool   `json:"access_granted"`
	Allotment     uint64 `json:"allotment,omitempty"`
	Metric        string `json:"metric,omitempty"`
	Error         string `json:"error,omitempty"`
	// Code is the machine-readable refusal reason, additive to the
	// `status`/`error` pair the shipped portal already parses. RetryAfter mirrors
	// the Retry-After header in the body so a portal can render a countdown
	// without reaching for a header it may not be allowed to read.
	Code       string `json:"code,omitempty"`
	RetryAfter int    `json:"retry_after,omitempty"`
}

type balanceResponse struct {
	Status        int    `json:"status"`
	SessionActive bool   `json:"session_active"`
	Metric        string `json:"metric,omitempty"`
	Usage         uint64 `json:"usage"`
	Allotment     uint64 `json:"allotment"`
	Remaining     uint64 `json:"remaining"`
	StartTime     int64  `json:"start_time,omitempty"`
	Error         string `json:"error,omitempty"`
	// Mac is the client this balance is about, resolved from the socket and
	// canonicalised, exactly as /session-state reports it. It is additive and
	// optional: a portal that ignores it parses the body it always did, and a
	// probe that sent `?mac=<somewhere else>` can see which device answered
	// instead of reading the (identical-looking) body as that device's balance.
	Mac string `json:"mac,omitempty"`
}

// sessionStateResponse is the body of GET /session-state. `state` is the
// machine-readable session state for `mac`: "none" (never had a session),
// "active" (allotment left) or "expired" (had a session that is used up).
type sessionStateResponse struct {
	Status int    `json:"status"`
	Mac    string `json:"mac"`
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
}

// HandleSessionState serves GET /session-state?mac=… — the session state of one
// client, which `/usage` cannot express: "-1/-1" is the same answer for a
// first-time visitor and for a customer whose paid session just ran out, so a
// portal could not tell them apart and could not offer a renewal.
//
// This endpoint is additive. `/usage` keeps answering `used/total` and `-1/-1`
// byte for byte because the shipped portal parses exactly those bytes, and
// `/balance` keeps its shape.
func HandleSessionState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	// The state of the client at the other end of the socket — the `mac` query
	// parameter this route used to accept is a claim by the caller about some
	// other device, and answering it let one client read another's state.
	macAddress, err := clientIdentity(w, r, "")
	if err != nil {
		// An unidentifiable client has no session, and the portal polls this
		// while rendering — so answer "none" rather than erroring. The sentinel
		// (and an empty lookup) is not a client either: the mac field stays in
		// the response shape but is empty, because echoing 00:00:00:00:00:00
		// published "unknown" as if it were an address (the leak observed on the
		// published pre15 artifact).
		mainLogger.WithError(err).Warn("MAC address lookup failed for /session-state; answering none")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(sessionStateResponse{Status: 1, Mac: "", State: string(merchant.SessionStateNone)})
		return
	}

	state, err := merchantProvider.inner.GetMerchant().GetSessionState(macAddress)
	if err != nil {
		mainLogger.WithFields(logrus.Fields{"mac": macAddress, "error": err}).Error("Error getting session state")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(sessionStateResponse{Status: 0, Mac: macAddress, Error: "failed to retrieve session state"})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(sessionStateResponse{Status: 1, Mac: macAddress, State: string(state)})
}

// sessionTicketResponse is the body of POST /session/ticket: the ticket the
// client presents later, and when it stops being accepted. The ticket is opaque
// to the client and carries no entitlement (see
// docs/architecture/session-ticket-decision.md).
type sessionTicketResponse struct {
	Status    int    `json:"status"`
	Error     string `json:"error,omitempty"`
	Code      string `json:"code,omitempty"`
	Ticket    string `json:"ticket,omitempty"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
}

// sessionRebindRequest is the body of POST /session/rebind. The ticket is the
// only field on purpose: the address a session moves to is never a client's
// claim — it is the socket's own source address, the same rule every other
// identity-bearing route follows.
type sessionRebindRequest struct {
	Ticket string `json:"ticket"`
}

// sessionRebindResponse answers a rebind with the session's state after the
// move, in the same `consumed/allotment` shape `/usage` uses, so a portal can
// show the customer what they have left without a second round trip.
type sessionRebindResponse struct {
	Status int    `json:"status"`
	Error  string `json:"error,omitempty"`
	Code   string `json:"code,omitempty"`
	Mac    string `json:"mac,omitempty"`
	Usage  string `json:"usage,omitempty"`
}

// writeJSONResponse keeps the two session-ticket routes' answers uniform: one
// place that sets the content type, the status and the body.
func writeJSONResponse(w http.ResponseWriter, status int, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// HandleSessionTicket serves POST /session/ticket — the caller's own session
// ticket. The client is resolved from the socket, so a ticket can only ever be
// issued for the session of the device asking; and a client with no session gets
// no ticket, because a ticket names a session and never grants one.
func HandleSessionTicket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	macAddress, err := clientMACFromSocket(r)
	if err != nil {
		mainLogger.WithError(err).WithField("remote_addr", r.RemoteAddr).
			Warn("Session ticket refused: the client has no resolvable identity")
		writeJSONResponse(w, http.StatusBadRequest, sessionTicketResponse{
			Status: 0, Code: errDeviceUnresolvedCode, Error: deviceUnresolvedMessage,
		})
		return
	}

	ticket, expiresAt, err := merchantProvider.inner.GetMerchant().IssueSessionTicket(macAddress)
	if err != nil {
		if errors.Is(err, merchant.ErrTicketNoSession) {
			// Nothing to name. /session-state already tells a portal whether this
			// is a first-time visitor or a spent session, so the honest answer here
			// is a distinct code rather than an empty ticket.
			mainLogger.WithField("mac", macAddress).
				Info("Session ticket refused: the client has no session to bind a ticket to")
			writeJSONResponse(w, http.StatusNotFound, sessionTicketResponse{
				Status: 0, Code: "no-session", Error: "no session to issue a ticket for",
			})
			return
		}
		mainLogger.WithFields(logrus.Fields{"mac": macAddress, "error": err}).
			Error("Could not issue a session ticket")
		writeJSONResponse(w, http.StatusInternalServerError, sessionTicketResponse{
			Status: 0, Code: "ticket-unavailable", Error: "could not issue a session ticket",
		})
		return
	}

	writeJSONResponse(w, http.StatusOK, sessionTicketResponse{
		Status: 1, Ticket: ticket, ExpiresAt: expiresAt,
	})
}

// HandleSessionRebind serves POST /session/rebind — the MAC-rotation path. The
// ticket says which session is asking; the socket says which address that
// session would be delivered to; the module decides, carrying the meter and the
// paid time across (see the merchant's RebindSession).
//
// The refusals are distinct on purpose, because a portal reacts differently to
// each: an unknown or invalid ticket means "ask for a fresh one", while a still
// authenticated attachment means "your old address is still online — try again
// once it is gone", and neither is "you have no session".
func HandleSessionRebind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	macAddress, err := clientMACFromSocket(r)
	if err != nil {
		mainLogger.WithError(err).WithField("remote_addr", r.RemoteAddr).
			Warn("Session rebind refused: the client has no resolvable identity")
		writeJSONResponse(w, http.StatusBadRequest, sessionRebindResponse{
			Status: 0, Code: errDeviceUnresolvedCode, Error: deviceUnresolvedMessage,
		})
		return
	}

	defer r.Body.Close()
	var request sessionRebindRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&request); err != nil || strings.TrimSpace(request.Ticket) == "" {
		writeJSONResponse(w, http.StatusBadRequest, sessionRebindResponse{
			Status: 0, Code: "invalid-request", Error: "a session ticket is required",
		})
		return
	}

	merchantImpl := merchantProvider.inner.GetMerchant()
	if _, err := merchantImpl.RebindSession(request.Ticket, macAddress); err != nil {
		switch {
		case errors.Is(err, merchant.ErrAttachmentActive):
			// Invariant 3: one session is delivered to one live address. Retrying
			// is the right portal behaviour once the old attachment is reaped, so
			// this is a conflict, not an error the customer caused.
			mainLogger.WithFields(logrus.Fields{"mac": macAddress, "error": err}).
				Info("Session rebind refused: the previous attachment is still authenticated")
			writeJSONResponse(w, http.StatusConflict, sessionRebindResponse{
				Status: 0, Code: "attachment-active",
				Error: "this session is still in use at its previous address; reconnect and try again once that device has left the network",
			})
		case errors.Is(err, merchant.ErrTicketMalformed), errors.Is(err, merchant.ErrTicketSignature),
			errors.Is(err, merchant.ErrTicketUnknown), errors.Is(err, merchant.ErrTicketExpired):
			// All four mean the same thing to a client: this ticket cannot be used,
			// ask for another one. The module restart that invalidates every ticket
			// (the memory-only key) lands here too.
			mainLogger.WithFields(logrus.Fields{"mac": macAddress, "error": err}).
				Warn("Session rebind refused: the ticket is not usable")
			writeJSONResponse(w, http.StatusForbidden, sessionRebindResponse{
				Status: 0, Code: "ticket-invalid", Error: "this session ticket is not valid; request a new one",
			})
		default:
			mainLogger.WithFields(logrus.Fields{"mac": macAddress, "error": err}).
				Error("Session rebind failed")
			writeJSONResponse(w, http.StatusInternalServerError, sessionRebindResponse{
				Status: 0, Code: "rebind-failed", Error: "could not rebind the session",
			})
		}
		return
	}

	usage, err := merchantImpl.GetUsage(macAddress)
	if err != nil {
		usage = ""
	}

	mainLogger.WithFields(logrus.Fields{"mac": macAddress, "usage": usage}).
		Info("Session rebind completed")
	writeJSONResponse(w, http.StatusOK, sessionRebindResponse{Status: 1, Mac: macAddress, Usage: usage})
}

func parseUsageString(usage string) (uint64, uint64, error) {
	parts := strings.Split(strings.TrimSpace(usage), "/")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid usage format: %s", usage)
	}

	used, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid usage value: %w", err)
	}

	allotment, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid allotment value: %w", err)
	}

	return used, allotment, nil
}

func HandleBalance(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	// Identity comes from the socket through the same resolver as every other
	// client-scoped route (see clientIdentity): canonical form so a lease in any
	// casing still finds the session that was created for this device, and the
	// unresolvable-device sentinel refused rather than used as a lookup key.
	macAddress, err := clientIdentity(w, r, "")
	if err != nil {
		// Client IP not in DHCP leases — can't identify device.
		// Return "no active session" instead of erroring, so the balance
		// page works even when lease is expired or missing (e.g. after
		// dnsmasq restart, or requests from non-DHCP clients).
		mainLogger.WithError(err).Debug("MAC lookup failed for /balance, returning no-session")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(balanceResponse{Status: 1, SessionActive: false})
		return
	}

	usage, err := merchantProvider.inner.GetMerchant().GetUsage(macAddress)
	if err != nil {
		mainLogger.WithFields(logrus.Fields{"mac": macAddress, "error": err}).Error("Error getting balance usage")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(balanceResponse{Status: 0, Error: "failed to retrieve usage data"})
		return
	}
	if usage == "-1/-1" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(balanceResponse{Status: 1, SessionActive: false, Mac: macAddress})
		return
	}

	used, allotment, err := parseUsageString(usage)
	if err != nil {
		mainLogger.WithFields(logrus.Fields{"mac": macAddress, "usage": usage, "error": err}).Error("Error parsing usage string")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(balanceResponse{Status: 0, Error: "failed to process usage data"})
		return
	}

	session, err := merchantProvider.inner.GetMerchant().GetSession(macAddress)
	if err != nil || session == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(balanceResponse{Status: 1, SessionActive: false, Mac: macAddress})
		return
	}

	remaining := uint64(0)
	if allotment > used {
		remaining = allotment - used
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(balanceResponse{
		Status:        1,
		SessionActive: true,
		Metric:        session.Metric,
		Usage:         used,
		Allotment:     allotment,
		Remaining:     remaining,
		StartTime:     session.StartTime,
		Mac:           macAddress,
	})
}

func HandleLightningInvoice(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		handleLightningInvoicePost(w, r)
	case http.MethodGet:
		handleLightningInvoiceGet(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handleLNInvoiceRoute is the `/ln-invoice` entry point registered by main. It
// exists so the two halves of the endpoint are dispatched explicitly: the POST
// (quote creation) and the GET (status poll) have different cost profiles and
// must not share a middleware chain.
func handleLNInvoiceRoute(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		// Quote creation only. The GET below is the poll loop a customer sits in
		// front of while paying: on any cadence the pinned portal SPA uses, it
		// must never be throttled, or the quota breaks the flow it protects.
		quoteCreateQuotaMiddleware(HandleLightningInvoice)(w, r)
		return
	}
	HandleLightningInvoice(w, r)
}

func handleLightningInvoicePost(w http.ResponseWriter, r *http.Request) {
	// Bound the body before parsing it. The request is ~120 bytes; MaxBytesReader
	// makes an oversized one a 413 instead of an allocation.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLightningInvoiceBodyBytes))
	if err != nil {
		mainLogger.WithError(err).Warn("Rejected oversized /ln-invoice request body")
		writeLightningRefusal(w, http.StatusRequestEntityTooLarge, codeRequestTooLarge,
			"Request body too large.", 0)
		return
	}

	var req lightningInvoiceRequest
	if err := json.Unmarshal(body, &req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(lightningInvoiceResponse{Status: 0, Error: "invalid request body"})
		return
	}

	mintURL := strings.TrimSpace(req.MintURL)
	if mintURL == "" {
		mintURL = strings.TrimSpace(req.Mint)
	}
	if req.Amount == 0 || mintURL == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(lightningInvoiceResponse{Status: 0, Error: "amount and mint_url are required"})
		return
	}
	if req.Amount > maxLightningInvoiceSats {
		mainLogger.WithField("amount", req.Amount).Warn("Rejected /ln-invoice amount above the ceiling")
		writeLightningRefusal(w, http.StatusBadRequest, codeAmountTooLarge,
			fmt.Sprintf("Amount too large: this TollGate accepts at most %d sats per invoice.", maxLightningInvoiceSats), 0)
		return
	}

	// The quote is bound to the client at the other end of the socket. The `mac`
	// field above is not read as identity: a caller-named address would bind the
	// quote — and the eventual grant — to a device that may not be the one
	// paying. When the body names a different address it is reported as ignored
	// (reportClientIdentity), which is what tells a harness that its quote went
	// to its own socket rather than to the MAC it sent.
	macAddress, err := clientIdentity(w, r, req.Mac)
	if err != nil {
		// A quote is only meaningful for a device that exists: the status poll
		// and the eventual grant are both bound to this address, and the quote
		// store is keyed by it. Creating one for 00:00:00:00:00:00 (or for an
		// empty lookup) wrote a record every unidentified client shared. Refuse
		// instead, with a code the portal can display.
		mainLogger.WithError(err).WithField("remote_addr", r.RemoteAddr).
			Warn("Refusing lightning invoice: the client has no resolvable identity")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(lightningInvoiceResponse{
			Status: 0,
			Error:  deviceUnresolvedMessage,
			Code:   errDeviceUnresolvedCode,
		})
		return
	}

	invoice, err := merchantProvider.inner.GetMerchant().RequestLightningInvoice(macAddress, mintURL, req.Amount)
	if err != nil {
		mainLogger.WithError(err).Warn("Failed to create lightning invoice")
		switch {
		case errors.Is(err, merchant.ErrTooManyQuotes):
			// A local refusal with a distinct code: the mint was never
			// contacted, so this says "we are being flooded", not "the mint is
			// down", and the client is asked to come back rather than to retry
			// immediately against a full table.
			writeLightningRefusal(w, http.StatusTooManyRequests, codeQuoteTableFull,
				"Too many unpaid invoices are already waiting. Pay an existing invoice or retry in a few minutes.", 60)
		case errors.Is(err, merchant.ErrMintBusyLocal):
			// Our own outbound budget toward the mint is spent. Refusing here is
			// what keeps our traffic from being the reason the mint answers 429.
			writeLightningRefusal(w, http.StatusTooManyRequests, codeMintBusyLocal,
				"The mint is receiving as many requests as it accepts right now — please retry in a few seconds.", 2)
		case errors.Is(err, merchant.ErrMintRateLimited):
			// The mint itself rate-limited our quote request. It is reachable
			// but refusing this client, so the tracker has demoted it from the
			// advertisement and the customer is told which condition happened.
			writeLightningRefusal(w, http.StatusTooManyRequests, codeMintRateLimited,
				"The mint is rate-limiting invoice requests right now — please choose another mint or retry in a few seconds.", 5)
		case errors.Is(err, merchant.ErrMintClosing):
			// The mint reported it is closing/sunsetting (NUT-04/NUT-05
			// disabled or a closing refusal): sticky lifecycle state removes it
			// from the advertisement; tell the customer clearly and keep the
			// structured code distinct from transient invoice failures.
			writeLightningRefusal(w, http.StatusBadGateway, codeMintClosing,
				"The selected mint is closing and cannot create invoices — please choose another mint.", 0)
		case errors.Is(err, merchant.ErrMintInvoiceFailed):
			// The mint answered/failed while creating the invoice. Return a
			// sanitized structured refusal; the full error stays in the log.
			writeLightningRefusal(w, http.StatusBadGateway, codeMintInvoiceFailed,
				"The mint could not create a Lightning invoice — please choose another mint or try again later.", 0)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(lightningInvoiceResponse{Status: 0, Error: "failed to create lightning invoice"})
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(lightningInvoiceResponse{
		Status:        1,
		Quote:         invoice.QuoteID,
		Invoice:       invoice.Invoice,
		MintURL:       invoice.MintURL,
		Amount:        invoice.Amount,
		Expiry:        invoice.Expiry,
		State:         invoice.State,
		AccessGranted: false,
	})
}

func handleLightningInvoiceGet(w http.ResponseWriter, r *http.Request) {
	quoteID := strings.TrimSpace(r.URL.Query().Get("quote"))
	if quoteID == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(lightningInvoiceResponse{Status: 0, Error: "quote is required"})
		return
	}

	// The MAC is not a lookup key here, it is the authorisation check: a quote is
	// only readable by the device that created it. It comes from the socket — a
	// `mac` query parameter would let any client name another device and read
	// that device's quote state. A poll that cannot be attributed must be refused
	// rather than attributed to 00:00:00:00:00:00, which every unidentified
	// client would share.
	macAddress, err := clientIdentity(w, r, "")
	if err != nil {
		mainLogger.WithError(err).WithField("remote_addr", r.RemoteAddr).
			Warn("Refusing lightning status poll: the client has no resolvable identity")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(lightningInvoiceResponse{
			Status: 0,
			Error:  deviceUnresolvedMessage,
			Code:   errDeviceUnresolvedCode,
		})
		return
	}

	// Quotes are bound to the device MAC at invoice creation time. Polling only
	// reveals status for that same device and access is granted to the recorded MAC.
	status, err := merchantProvider.inner.GetMerchant().GetLightningInvoiceStatus(quoteID, macAddress)
	if err != nil {
		// A PAID purchase whose access could not be applied is NOT a status
		// lookup failure, and answering it like one is how a customer ends up
		// paying and staring at a portal that never says why (measured on the
		// bench MT3000, 2026-09-26: state=PAID, merchant wallet +1 sat,
		// access_granted never true). It is logged at ERROR with the client and
		// the quote, and answered with its own code and a message that tells the
		// customer the payment was received and not to pay again.
		if errors.Is(err, merchant.ErrAccessGrantNotApplied) {
			mainLogger.WithError(err).WithFields(logrus.Fields{
				"quote": quoteID,
				"mac":   macAddress,
			}).Error("A PAID purchase could not be granted: the invoice settled but the access was NOT applied — the client keeps no allotment until the grant succeeds")
			writeLightningRefusal(w, http.StatusServiceUnavailable, codeAccessGrantFailed,
				"Your payment was received, but the router could not open the gate for this device yet. Do NOT pay again — access is retried automatically and opens as soon as the router can apply it.", 15)
			return
		}

		statusCode := http.StatusInternalServerError
		if errors.Is(err, merchant.ErrQuoteNotFound) {
			statusCode = http.StatusNotFound
		}
		mainLogger.WithError(err).Warn("Failed to fetch lightning invoice status")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		json.NewEncoder(w).Encode(lightningInvoiceResponse{Status: 0, Error: "failed to fetch invoice status"})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(lightningInvoiceResponse{
		Status:        1,
		Quote:         status.QuoteID,
		MintURL:       status.MintURL,
		Amount:        status.Amount,
		State:         status.State,
		AccessGranted: status.AccessGranted,
		Allotment:     status.Allotment,
		Metric:        status.Metric,
	})
}

// versionRequested reports whether the daemon was invoked with the
// --version flag. The daemon takes no other command-line arguments;
// OpenWrt package CI runs binaries with --version and expects the
// version string on stdout.
func versionRequested(args []string) bool {
	if len(args) < 2 {
		return false
	}
	return args[1] == "--version" || args[1] == "-version"
}

// registerAPIHandlers binds every route the money path serves, in the shape it
// always had. It runs from bindAndServeAPI, i.e. BEFORE the merchant exists —
// which is why every mint-dependent route is wrapped in requireStarted.
// /whoami is deliberately not: it echoes the caller's own address and needs no
// merchant, so it keeps answering for real while the wallet is loading.
func registerAPIHandlers(mux *http.ServeMux) {
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit / endpoint")
		RateLimitMiddleware(CorsMiddleware(requireStarted(HandleRoot)))(w, r)
	})

	mux.HandleFunc("/whoami", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /whoami endpoint")
		CorsMiddleware(handler)(w, r)
	})

	mux.HandleFunc("/owner-payout-status", CorsMiddleware(handleOwnerPayoutStatus))

	mux.HandleFunc("/ln-invoice", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /ln-invoice endpoint")
		CorsMiddleware(requireStarted(handleLNInvoiceRoute))(w, r)
	})

	mux.HandleFunc("/balance", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /balance endpoint")
		CorsMiddleware(requireStarted(HandleBalance))(w, r)
	})

	mux.HandleFunc("/usage", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /usage endpoint")
		CorsMiddleware(requireStarted(HandleUsage))(w, r)
	})

	mux.HandleFunc("/session-state", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /session-state endpoint")
		CorsMiddleware(requireStarted(HandleSessionState))(w, r)
	})

	// /wan-health is intentionally not gated: the upstream Wi-Fi snapshot is
	// useful while the wallet/mint is still starting, and it carries no money
	// or secret data.
	mux.HandleFunc("/wan-health", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /wan-health endpoint")
		CorsMiddleware(handleWANHealth)(w, r)
	})

	// Privacy-safe mining counters (fixed labels only; no client/worker data).
	// Available read-only on the local API even when mining is disabled (zeros).
	mux.HandleFunc("/mining-metrics", func(w http.ResponseWriter, r *http.Request) {
		mining.MetricsHandler(func() mining.Stats {
			if miningBackend == nil {
				return mining.Stats{}
			}
			return miningBackend.Stats()
		}).ServeHTTP(w, r)
	})

	registerIdentityRoutes(mux)
}

// registerIdentityRoutes is the optional identity block, unchanged by the boot
// reordering and deliberately not gated: the routes derive a network identity
// (npub, IPv4, MACs, BIP39 seed) from the existing merchant private key in
// identities.json (owned_identities[0].privatekey) and never touch the
// merchant. As before, if identities.json is missing, malformed, or has no
// usable key, the routes are simply not registered and TollGate boots and
// serves all existing endpoints normally.
func registerIdentityRoutes(mux *http.ServeMux) {
	// --- Session tickets (additive) ----------------------------------------
	// POST /session/ticket issues a memory-only handle for the caller's OWN
	// session (see docs/architecture/session-ticket-decision.md); POST
	// /session/rebind moves that session to the caller's current address after a
	// MAC rotation, carrying the byte meter and the paid time with it. Both
	// resolve the client from the socket, like every other identity-bearing
	// route; the ticket itself never carries an entitlement.
	mux.HandleFunc("/session/ticket", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /session/ticket endpoint")
		CorsMiddleware(HandleSessionTicket)(w, r)
	})

	mux.HandleFunc("/session/rebind", func(w http.ResponseWriter, r *http.Request) {
		mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /session/rebind endpoint")
		CorsMiddleware(HandleSessionRebind)(w, r)
	})

	// --- Identity derivation (additive, optional) --------------------------
	// Derive network identity (npub, IPv4, MACs, BIP39 seed) from the existing
	// merchant private key in identities.json (owned_identities[0].privatekey).
	// This is a bonus feature: if identities.json is missing, malformed, or has
	// no usable key, the routes are simply not registered and TollGate boots and
	// serves all existing endpoints normally. No existing endpoint is touched.
	identityPrivKey := ""
	if ids := configManager.GetIdentities(); ids != nil && len(ids.OwnedIdentities) > 0 {
		identityPrivKey = ids.OwnedIdentities[0].PrivateKey
	}
	if identityPrivKey == "" {
		mainLogger.Warn("identity: no merchant private key in identities.json — /identity routes disabled")
	} else if _, err := identity.Derive(identityPrivKey); err != nil {
		mainLogger.WithError(err).Warn("identity: merchant private key invalid — /identity routes disabled")
		identityPrivKey = ""
	}
	if identityPrivKey != "" {
		mux.HandleFunc("/identity", func(w http.ResponseWriter, r *http.Request) {
			mainLogger.WithField("remote_addr", r.RemoteAddr).Debug("Hit /identity endpoint")
			CorsMiddleware(handleIdentityDerive(identityPrivKey))(w, r)
		})
		// reveal-seed accepts a 12-word BIP39 mnemonic and raw private key —
		// POST-only so the request is intentional and never cached/prefetched.
		mux.HandleFunc("/identity/reveal-seed", func(w http.ResponseWriter, r *http.Request) {
			mainLogger.WithField("remote_addr", r.RemoteAddr).Warn("Hit /identity/reveal-seed endpoint (sensitive)")
			CorsMiddleware(handleIdentityRevealSeed(identityPrivKey))(w, r)
		})
		mainLogger.Info("identity: /identity and /identity/reveal-seed routes registered")
	}
}

func main() {
	fmt.Println("Starting Tollgate Core")
	installShutdownHandler()

	// The money path was bound and is being served from init() — BEFORE the
	// mint-dependent construction — so :2121 accepts a connection, and answers
	// an explicit "starting" refusal, while the mints and the wallet are still
	// loading. All that is left here is to keep the process alive, and to exit
	// if the money path itself dies.
	if apiListener == nil || apiHTTPServer == nil {
		mainLogger.Fatal("The payment API was never bound: the boot sequence did not run")
	}

	// Converge the operator-settable network settings that config.json declares
	// onto this router: the private network's SSID/passphrase/encryption (into
	// UCI, which hostapd reads) and which network may reach the administration
	// surfaces (a generated fw4 include). Both are compare-and-converge, so a
	// router that already matches the file reports `unchanged` and nothing on
	// the wire moves — which is what makes this safe to run here, where procd
	// respawns the process and a needless `fw4 reload` or wireless bounce on
	// every respawn would be worse than the drift it fixes.
	for _, result := range cli.ApplyOperatorSettings(mainConfig) {
		fields := logrus.Fields{"setting": result.Setting, "status": result.Status}
		if result.Detail != "" {
			fields["detail"] = result.Detail
		}
		if result.Warning != "" {
			fields["warning"] = result.Warning
		}
		mainLogger.WithFields(fields).Info("Operator setting converged")
	}

	mainLogger.Info("Starting HTTP server on all interfaces...")

	if err := <-apiServeErr; err != nil {
		mainLogger.WithError(err).Fatal("Failed to serve the payment API")
	}
	mainLogger.Fatal("The payment API stopped serving")
}

// installShutdownHandler gives the module the shutdown path it did not have:
// nothing called valve.Stop, so a service restart (`tollgate-wrt restart`)
// killed the process — and every ndsctl invocation that was in flight with it —
// and the kills landed in the log as ndsctl failures that nothing had claimed.
//
// procd stops the service with SIGTERM. The handler drains the ndsctl
// invocations that are in flight and then exits. The drain is bounded (twice
// valve.Stop's drain budget) so a stop can never hang the service: procd
// SIGKILLs what does not exit.
func installShutdownHandler() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		sig := <-signals
		mainLogger.WithField("signal", sig.String()).Info("Stopping: draining the ndsctl invocations that are in flight, so a restart does not end a child that was about to answer")
		if miningBackend != nil {
			if err := miningBackend.Stop(); err != nil {
				mainLogger.WithError(err).Warn("Stopping mining backend failed")
			}
		}
		valve.Stop()
		mainLogger.WithField("signal", sig.String()).Info("Stopped")
		os.Exit(0)
	}()
}

func isLocalRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

func getIP(r *http.Request) string {
	if isLocalRequest(r) {
		ip := r.Header.Get("X-Real-Ip")
		if ip != "" {
			return strings.TrimSpace(ip)
		}

		ips := r.Header.Get("X-Forwarded-For")
		if ips != "" {
			return strings.TrimSpace(strings.Split(ips, ",")[0])
		}
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

var privateCIDRs []net.IPNet

func init() {
	for _, cidr := range []string{
		"192.168.0.0/16",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"127.0.0.0/8",
		"fd00::/8",
		"::1/128",
	} {
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			panic(fmt.Sprintf("invalid CIDR %s: %v", cidr, err))
		}
		privateCIDRs = append(privateCIDRs, *n)
	}
}

// isSameHost reports whether the Origin's host matches the host the client
// addressed this API by, ignoring port: origins are scheme+host+port, so the
// router's own portal served from another port (uhttpd :2051 calling the API
// on :2121) is cross-origin yet must stay allowed.
func isSameHost(origin, requestHost string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	originHost := strings.ToLower(u.Hostname())
	if originHost == "" {
		return false
	}
	reqHost := strings.ToLower(requestHost)
	if h, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = h
	}
	return originHost == reqHost
}

func isLocalOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()

	if ip := net.ParseIP(host); ip != nil {
		for _, n := range privateCIDRs {
			if n.Contains(ip) {
				return true
			}
		}
		return false
	}

	if host == "localhost" {
		return true
	}

	addrs, err := net.LookupHost(host)
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if ip := net.ParseIP(addr); ip != nil {
			for _, n := range privateCIDRs {
				if n.Contains(ip) {
					return true
				}
			}
		}
	}
	return false
}

// handleIdentityDerive returns an http.HandlerFunc that serves the public,
// non-sensitive derived identity (npub, IPv4, MACs) as JSON for the given
// merchant private key. Registered at GET /identity.
func handleIdentityDerive(privKey string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		derived, err := identity.Derive(privKey)
		if err != nil {
			mainLogger.WithError(err).Error("identity: derive failed")
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(derived)
	}
}

// handleIdentityRevealSeed accepts a 12-word BIP39 mnemonic in the POST body
// and returns the full identity (private key, npub, IPv4, MACs, mnemonic).
// POST-only: a non-POST request gets 405 Method Not Allowed.
// Registered at POST /identity/reveal-seed.
func handleIdentityRevealSeed(_ string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLocalRequest(r) {
			http.Error(w, "forbidden: loopback only", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed: use POST", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1024))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mnemonic := strings.TrimSpace(string(body))
		full, err := identity.DeriveFromMnemonic(mnemonic)
		if err != nil {
			mainLogger.WithError(err).Error("identity: mnemonic recovery failed")
			http.Error(w, "invalid mnemonic", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(full)
	}
}
