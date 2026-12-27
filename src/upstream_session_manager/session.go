package upstream_session_manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	merchant_types "github.com/OpenTollGate/tollgate-module-basic-go/src/merchant_types"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollgate_protocol"
	"github.com/nbd-wtf/go-nostr"
	"github.com/sirupsen/logrus"
)

// UpstreamSession represents a single upstream gateway session
// Simplified: only tracks gateway IP and usage, no customer identity needed
type UpstreamSession struct {
	// Session identification (minimal)
	GatewayIP string // The only identifier we need

	// Advertisement and pricing
	Advertisement     *nostr.Event
	AdvertisementInfo *tollgate_protocol.AdvertisementInfo
	SelectedPricing   *tollgate_protocol.PricingOption

	// Session state
	TotalAllotment uint64
	RenewalOffset  uint64
	CreatedAt      time.Time
	LastPaymentAt  time.Time
	TotalSpent     uint64
	PaymentCount   int
	Status         SessionStatus

	// Usage tracking
	UsageTracker *UpstreamUsageTracker
	trackerMu    sync.Mutex // Protects tracker creation/stopping

	// Payment state
	paymentMu          sync.Mutex // Protects payment operations
	paymentInProgress  bool       // True when payment is being sent
	lastPaymentAttempt time.Time  // Last time we attempted payment

	// Dependencies
	configManager    *config_manager.ConfigManager
	merchantProvider merchant_types.MerchantProvider
	// pubkey is the upstream advertisement key; recorder observes this
	// session for the local reputation history. Both may be empty/nil.
	pubkey   string
	recorder SessionRecorder

	// Cold-start bootstrap (#239): armed when reseller mode is active, no
	// upstream session is up and the wallet has no balance at the upstream's
	// mints. See bootstrap.go.
	bootstrap bootstrapState
	// bootstrapForwarder overrides where the whole-proof forward is sent. nil
	// means postTokenToUpstream (production); tests inject a fake so the state
	// machine is exercised without a live upstream.
	bootstrapForwarder proofForwarder
}

// NewUpstreamSession creates a new upstream session and starts tracking.
// It first checks if the upstream already has an active session (recovery case).
// If an existing session is found, tracking starts immediately without a funds check.
// If no session exists, the tracker will trigger payment via HandleRenewal (which checks funds).
func NewUpstreamSession(
	gatewayIP string,
	interfaceName string,
	advertisement *nostr.Event,
	adInfo *tollgate_protocol.AdvertisementInfo,
	configManager *config_manager.ConfigManager,
	merchantProvider merchant_types.MerchantProvider,
	recorder SessionRecorder,
) (*UpstreamSession, error) {
	// Get config for renewal offsets
	config := configManager.GetConfig()
	var renewalOffset uint64
	var preferredAllotment uint64
	switch adInfo.Metric {
	case "milliseconds":
		renewalOffset = config.UpstreamSessionManager.Sessions.MillisecondRenewalOffset
		preferredAllotment = config.UpstreamSessionManager.Sessions.PreferredSessionIncrementsMilliseconds
	case "bytes":
		renewalOffset = config.UpstreamSessionManager.Sessions.BytesRenewalOffset
		preferredAllotment = config.UpstreamSessionManager.Sessions.PreferredSessionIncrementsBytes
	default:
		return nil, fmt.Errorf("unsupported metric: %s", adInfo.Metric)
	}

	// A renewal offset at or above the preferred increment is structurally
	// self-contradictory: the allotment purchasable from any advertisement is
	// at most the preferred increment (up to MinSteps forcing more), so the
	// renewal check would fire at near-zero usage on every session (#430).
	// The tracker clamps the effective offset to half the purchased
	// allotment at runtime; say so loudly here so operators notice the
	// config that needs fixing.
	if preferredAllotment > 0 && renewalOffset >= preferredAllotment {
		logger.WithFields(logrus.Fields{
			"gateway":             gatewayIP,
			"metric":              adInfo.Metric,
			"renewal_offset":      renewalOffset,
			"preferred_increment": preferredAllotment,
		}).Warn("⚠️  Renewal offset ≥ preferred session increment — every purchase would trigger an immediate renewal; runtime clamps to half the purchased allotment (#430)")
	}

	// Check if upstream already has an active session (e.g. after restart/reconnect).
	// If so, we skip the funds check and just resume tracking.
	// If not (usage == 0 && allotment == 0), the tracker will trigger HandleRenewal
	// which performs the funds check before attempting payment.
	existingUsage, existingAllotment, probeErr := fetchUsageFromGateway(gatewayIP)
	hasExistingSession := probeErr == nil && existingAllotment > 0

	if hasExistingSession {
		logger.WithFields(logrus.Fields{
			"gateway":   gatewayIP,
			"usage":     existingUsage,
			"allotment": existingAllotment,
		}).Info("♻️  Existing upstream session detected - resuming tracking without new payment")
	}

	pubkey := ""
	if advertisement != nil {
		pubkey = advertisement.PubKey
	}
	session := &UpstreamSession{
		GatewayIP:         gatewayIP,
		Advertisement:     advertisement,
		AdvertisementInfo: adInfo,
		SelectedPricing:   nil, // Will be set by HandleRenewal before each payment
		TotalAllotment:    0,   // Will be set by first payment or tracker
		RenewalOffset:     renewalOffset,
		CreatedAt:         time.Now(),
		LastPaymentAt:     time.Time{},
		TotalSpent:        0,
		PaymentCount:      0,
		Status:            SessionActive,
		UsageTracker:      nil,
		configManager:     configManager,
		merchantProvider:  merchantProvider,
		pubkey:            pubkey,
		recorder:          recorder,
	}

	if !hasExistingSession {
		// No existing session: normally verify we have funds before starting the
		// tracker, so we fail fast with a clear error rather than creating a
		// tracker that will immediately fail to pay.
		//
		// The exception is the cold-start reseller (#239): it has no upstream
		// session AND no balance, so requiring funds here would refuse to create
		// the very session the bootstrap path needs in order to forward the first
		// customer proof. Arm bootstrap mode instead of failing. Inert unless
		// reseller mode is active.
		if !session.EnsureBootstrapForColdStart() {
			if _, err := selectCompatiblePricingWithFunds(
				adInfo.PricingOptions,
				merchantProvider.GetMerchant(),
				preferredAllotment,
				adInfo.StepSize,
			); err != nil {
				return nil, fmt.Errorf("no compatible pricing with funds: %w", err)
			}
		}
	}

	// Start tracker - it will handle initial payment if needed (usage == 0/0),
	// or just monitor if an existing session was found.
	if err := session.StartUsageTracker(interfaceName); err != nil {
		return nil, fmt.Errorf("failed to start usage tracker: %w", err)
	}

	logger.WithFields(logrus.Fields{
		"gateway":              gatewayIP,
		"metric":               adInfo.Metric,
		"has_existing_session": hasExistingSession,
	}).Info("✅ NEW SESSION: Created and started tracking")

	return session, nil
}

// fetchUsageFromGateway fetches the current usage/allotment from the upstream gateway.
// Returns (0, 0, nil) when the upstream reports -1/-1 (no active session).
func fetchUsageFromGateway(gatewayIP string) (usage, allotment uint64, err error) {
	// Reuse the same logic as UpstreamUsageTracker.fetchUpstreamUsage
	tmp := &UpstreamUsageTracker{gatewayIP: gatewayIP}
	return tmp.fetchUpstreamUsage()
}

// StartUsageTracker creates and starts the usage tracker for this session
// This should only be called ONCE per session (protected by mutex)
func (s *UpstreamSession) StartUsageTracker(interfaceName string) error {
	s.trackerMu.Lock()
	defer s.trackerMu.Unlock()

	// Prevent creating multiple trackers
	if s.UsageTracker != nil {
		logger.WithField("gateway", s.GatewayIP).Warn("⚠️  Usage tracker already exists, not creating new one")
		return nil
	}

	logger.WithFields(logrus.Fields{
		"gateway":         s.GatewayIP,
		"metric":          s.AdvertisementInfo.Metric,
		"total_allotment": s.TotalAllotment,
		"renewal_offset":  s.RenewalOffset,
		"interface":       interfaceName,
		"tracker_type":    fmt.Sprintf("%s-based", s.AdvertisementInfo.Metric),
	}).Info("🔍 Creating usage tracker for session monitoring")

	// Create renewal callback that calls our HandleRenewal method
	renewalCallback := func(gatewayIP string, currentUsage uint64) error {
		return s.HandleRenewal(currentUsage)
	}

	// Create the new unified upstream usage tracker
	// It works for both time and data metrics by polling :2121/usage
	tracker := NewUpstreamUsageTracker(
		s.GatewayIP,
		s.RenewalOffset,
		renewalCallback,
	)
	if s.recorder != nil {
		pubkey := s.pubkey
		recorder := s.recorder
		tracker.SetObserver(func(usage, allotment uint64, pollErr error) {
			recorder.UsageObserved(pubkey, usage, allotment, pollErr)
		})
	}

	// Start the tracker
	err := tracker.Start()
	if err != nil {
		return fmt.Errorf("failed to start usage tracker: %w", err)
	}

	s.UsageTracker = tracker

	logger.WithFields(logrus.Fields{
		"gateway":      s.GatewayIP,
		"metric":       s.AdvertisementInfo.Metric,
		"tracker_type": fmt.Sprintf("%s-based", s.AdvertisementInfo.Metric),
	}).Info("✅ Usage tracker successfully started and monitoring session")

	return nil
}

// StopUsageTracker stops the usage tracker if it exists
func (s *UpstreamSession) StopUsageTracker() {
	s.trackerMu.Lock()
	defer s.trackerMu.Unlock()

	if s.UsageTracker != nil {
		s.UsageTracker.Stop()
		s.UsageTracker = nil
		logger.WithField("gateway", s.GatewayIP).Info("⏹️  Usage tracker stopped")
	}
}

// HandleRenewal is called by the tracker when renewal is needed
// This handles both initial payment (-1/-1) and actual renewals
func (s *UpstreamSession) HandleRenewal(currentUsage uint64) error {
	// Cold start (reseller bootstrap, #239): a freshly configured reseller has
	// no upstream session and no ecash balance, so the wallet-funded payment
	// below can never succeed — it would log "no compatible pricing with funds"
	// on every poll, forever, and the first customer would never get a link.
	// Arm bootstrap mode instead and return: the first customer proof is
	// forwarded whole by ForwardFirstProof, which establishes the upstream
	// session; renewals then resume on the normal path.
	//
	// This is inert unless reseller mode is active, so direct gateways are
	// unaffected.
	//
	// LOCKING: must run before paymentMu is taken. The candidate check
	// re-enters paymentMu (hasEstablishedUpstreamSession reads TotalAllotment
	// under it) and sync.Mutex is not reentrant: under the lock this call
	// self-deadlocked every reseller-mode renewal.
	if s.EnsureBootstrapForColdStart() {
		return nil
	}

	// Acquire payment mutex to prevent concurrent payments
	s.paymentMu.Lock()
	defer s.paymentMu.Unlock()

	// Throttle payment attempts (minimum 5 seconds between attempts)
	// Check this FIRST, before checking paymentInProgress
	if time.Since(s.lastPaymentAttempt) < 5*time.Second {
		return nil
	}

	// Check if payment already in progress
	if s.paymentInProgress {
		// Update lastPaymentAttempt to continue throttling
		s.lastPaymentAttempt = time.Now()
		return nil
	}

	// Mark payment as in progress
	s.paymentInProgress = true
	s.lastPaymentAttempt = time.Now()
	defer func() {
		s.paymentInProgress = false
	}()

	logger.WithFields(logrus.Fields{
		"gateway":       s.GatewayIP,
		"current_usage": currentUsage,
		"allotment":     s.TotalAllotment,
	}).Info("💳 Processing payment request (initial or renewal)")

	// Calculate steps based on preferred increments
	config := s.configManager.GetConfig()
	var preferredAllotment uint64
	switch s.AdvertisementInfo.Metric {
	case "milliseconds":
		preferredAllotment = config.UpstreamSessionManager.Sessions.PreferredSessionIncrementsMilliseconds
	case "bytes":
		preferredAllotment = config.UpstreamSessionManager.Sessions.PreferredSessionIncrementsBytes
	}

	// Select pricing option with sufficient funds for our desired payment
	selectedPricing, err := selectCompatiblePricingWithFunds(
		s.AdvertisementInfo.PricingOptions,
		s.merchantProvider.GetMerchant(),
		preferredAllotment,
		s.AdvertisementInfo.StepSize,
	)
	if err != nil {
		logger.WithFields(logrus.Fields{
			"gateway": s.GatewayIP,
			"error":   err,
		}).Error("❌ No compatible pricing with sufficient funds found")
		return fmt.Errorf("no compatible pricing with funds: %w", err)
	}
	s.SelectedPricing = selectedPricing

	steps := preferredAllotment / s.AdvertisementInfo.StepSize
	if steps < selectedPricing.MinSteps {
		steps = selectedPricing.MinSteps
	}
	if steps == 0 {
		steps = 1
	}

	// Send payment
	allotment, err := s.sendPayment(steps)
	if err != nil {
		return fmt.Errorf("payment failed: %w", err)
	}

	// Update session state
	s.TotalAllotment = allotment
	s.LastPaymentAt = time.Now()
	s.PaymentCount++
	s.TotalSpent += steps * s.SelectedPricing.PricePerStep

	// The reputation history observes the purchase. It must never be able to
	// fail the payment: the recorder is a passive sink.
	if s.recorder != nil {
		s.recorder.PaymentSucceeded(s.pubkey, steps*s.SelectedPricing.PricePerStep, allotment, time.Now().UTC())
	}

	// Notify tracker of new allotment
	// TODO: Update tracker interface to accept UpstreamSession or just allotment value
	// For now, tracker will detect the change on next poll

	logger.WithFields(logrus.Fields{
		"gateway":       s.GatewayIP,
		"new_allotment": allotment,
		"payment_count": s.PaymentCount,
		"total_spent":   s.TotalSpent,
	}).Info("Payment successful, session updated")

	return nil
}

// sendPayment sends a payment (initial or renewal) and returns the allotment
// Uses new simplified protocol: POST plain text Cashu token
func (s *UpstreamSession) sendPayment(steps uint64) (uint64, error) {
	// Create payment token
	amount := steps * s.SelectedPricing.PricePerStep
	token, err := s.merchantProvider.GetMerchant().CreatePaymentTokenWithOverpayment(
		s.SelectedPricing.MintURL,
		amount,
		10000, // overpayment tolerance
		100,   // overpayment buffer
	)
	if err != nil {
		return 0, fmt.Errorf("failed to create payment token: %w", err)
	}

	// POST plain text token to upstream (new simplified protocol!)
	logger.WithFields(logrus.Fields{
		"gateway": s.GatewayIP,
		"amount":  amount,
		"steps":   steps,
	}).Info("💸 Sending payment to upstream")

	allotment, err := postTokenToUpstream(s.GatewayIP, token)
	if err != nil {
		// Recover the token: this is our own wallet-funded payment, so a
		// failed POST must not strand the proofs.
		s.recoverToken(token, err)
		return 0, err
	}

	return allotment, nil
}

// postTokenToUpstream POSTs a Cashu token verbatim to the upstream gateway's
// payment endpoint (:2121/) and returns the allotment from the session event
// (kind 1022) the upstream answers with.
//
// The token is sent exactly as given — this function never swaps, splits or
// re-issues it. That is what lets the bootstrap path of #239 forward the
// customer's first proof whole, and what makes the warm path's own
// wallet-funded payment a straight passthrough of the token the merchant
// created. The caller owns any recovery of a token it still controls (see
// UpstreamSession.recoverToken); the bootstrap caller deliberately does not
// recover, because the proof it forwarded belongs to the customer and its fate
// is subject to reconciliation.
func postTokenToUpstream(gatewayIP, token string) (uint64, error) {
	url := gatewayURL(gatewayIP, "2121", "")
	client := &http.Client{Timeout: 30 * time.Second}

	req, err := http.NewRequest("POST", url, bytes.NewBufferString(token))
	if err != nil {
		return 0, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "text/plain")
	req.Close = true

	resp, err := client.Do(req)
	if err != nil {
		logger.WithFields(logrus.Fields{
			"gateway": gatewayIP,
			"error":   err,
		}).Error("❌ HTTP POST failed")
		return 0, fmt.Errorf("failed to send payment: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, fmt.Errorf("failed to read response: %w", err)
	}

	// Check for error responses (notice events or HTTP errors)
	if resp.StatusCode != http.StatusOK {
		// Try to parse as notice event (kind 21023) to get error message
		var noticeEvent nostr.Event
		if json.Unmarshal(body, &noticeEvent) == nil && noticeEvent.Kind == 21023 {
			return 0, fmt.Errorf("payment rejected by upstream: %s", noticeEvent.Content)
		}

		// Generic error response
		return 0, fmt.Errorf("payment rejected: %d - %s", resp.StatusCode, string(body))
	}

	// Parse session event from response (kind 1022)
	var sessionEvent nostr.Event
	if err := json.Unmarshal(body, &sessionEvent); err != nil {
		return 0, fmt.Errorf("failed to parse session event: %w", err)
	}

	// Verify it's a session event
	if sessionEvent.Kind != 1022 {
		return 0, fmt.Errorf("unexpected event kind: %d (expected 1022)", sessionEvent.Kind)
	}

	// Extract allotment from session event tags
	var allotment uint64
	for _, tag := range sessionEvent.Tags {
		if len(tag) >= 2 && tag[0] == "allotment" {
			allotment, err = strconv.ParseUint(tag[1], 10, 64)
			if err != nil {
				return 0, fmt.Errorf("invalid allotment in session event: %s", tag[1])
			}
			break
		}
	}

	if allotment == 0 {
		return 0, fmt.Errorf("no allotment found in session event")
	}

	logger.WithFields(logrus.Fields{
		"gateway":   gatewayIP,
		"allotment": allotment,
	}).Info("✅ Payment accepted by upstream")

	go triggerNdsSession(gatewayIP)

	return allotment, nil
}

func triggerNdsSession(gatewayIP string) {
	// SSRF guard: reject loopback, link-local, and unspecified addresses so a
	// malicious or corrupt GatewayIP cannot coax us into hitting the local box
	// (matches the TriggerCaptivePortalSession pattern in tollgate_prober.go).
	if isNonRoutableIP(gatewayIP) {
		logger.WithField("gateway", gatewayIP).
			Debug("NDS session trigger skipped: non-routable gateway IP")
		return
	}

	url := gatewayURL(gatewayIP, "80", "")
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error { return nil },
	}
	resp, err := client.Get(url)
	if err != nil {
		logger.WithField("gateway", gatewayIP).Debug("NDS session trigger failed (non-critical)")
		return
	}
	defer resp.Body.Close()
	io.ReadAll(resp.Body)
	logger.WithFields(logrus.Fields{
		"gateway": gatewayIP,
		"status":  resp.StatusCode,
	}).Debug("NDS session triggered post-payment")
}

// isNonRoutableIP reports whether ipStr refers to a loopback, link-local, or
// unspecified address. Hostnames are resolved and every returned address is
// checked; a failure to resolve is treated as non-routable to fail closed.
func isNonRoutableIP(ipStr string) bool {
	host := ipStr
	if h, _, err := net.SplitHostPort(ipStr); err == nil {
		host = h
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
	}
	addrs, err := net.LookupHost(host)
	if err != nil {
		return true
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip != nil && (ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()) {
			return true
		}
	}
	return false
}

// recoverToken attempts to recover a failed payment token
func (s *UpstreamSession) recoverToken(token string, originalErr error) {
	// Get mint URL from selected pricing
	mintURL := ""
	if s.SelectedPricing != nil {
		mintURL = s.SelectedPricing.MintURL
	}

	// Call the token recovery utility
	recoverFailedPaymentToken(s.merchantProvider.GetMerchant(), token, mintURL, originalErr)
}

// Stop stops the session (stops tracker and marks as expired)
// This is the main cleanup method
func (s *UpstreamSession) Stop() {
	s.stop("stop")
}

// stop is Stop with a reason for the reputation history. The interface's
// Stop() keeps its old name; the disconnect path uses the reason.
func (s *UpstreamSession) stop(reason string) {
	s.StopUsageTracker()
	if s.recorder != nil && s.pubkey != "" {
		s.recorder.SessionEnded(s.pubkey, reason)
	}
}

// selectCompatiblePricingWithFunds finds a pricing option that matches our available mints
// and has sufficient balance to make the desired payment
func selectCompatiblePricingWithFunds(
	options []tollgate_protocol.PricingOption,
	merchantImpl merchant_types.PaymentMerchant,
	preferredAllotment uint64,
	stepSize uint64,
) (*tollgate_protocol.PricingOption, error) {
	ourMints := merchantImpl.GetAcceptedMints()

	for _, option := range options {
		for _, ourMint := range ourMints {
			if option.MintURL == ourMint.URL {
				balance := merchantImpl.GetBalanceByMint(option.MintURL)

				// Calculate required payment for preferred allotment
				steps := preferredAllotment / stepSize
				if steps < option.MinSteps {
					steps = option.MinSteps
				}
				if steps == 0 {
					steps = 1
				}
				requiredAmount := steps * option.PricePerStep

				if balance >= requiredAmount {
					logger.WithFields(logrus.Fields{
						"mint":            option.MintURL,
						"price_per_step":  option.PricePerStep,
						"balance":         balance,
						"required_amount": requiredAmount,
					}).Info("✅ Selected compatible pricing with sufficient balance")
					return &option, nil
				}

				logger.WithFields(logrus.Fields{
					"mint":            option.MintURL,
					"balance":         balance,
					"required_amount": requiredAmount,
				}).Debug("⚠️  Mint has insufficient balance, trying next option")
			}
		}
	}

	return nil, fmt.Errorf("no compatible mints with sufficient funds found")
}

// GetIdentifier returns the session identifier (gateway IP)
func (s *UpstreamSession) GetIdentifier() string {
	return s.GatewayIP
}
