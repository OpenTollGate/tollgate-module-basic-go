package wireless_gateway_manager

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
)

type Candidate struct {
	BSSID     string
	Signal    int
	Radio     string
	IfaceName string
	SSID      string
}

type ResellerModeChecker interface {
	IsResellerModeActive() bool
}

type UpstreamManager struct {
	connector ConnectorInterface
	scanner   ScannerInterface
	reseller  ResellerModeChecker
	config    UpstreamManagerConfig
	stopChan  chan struct{}
	// writerMu coordinates in-process radio/UCI writers, including DHCP waits.
	writerMu             sync.Mutex
	tickCount            atomic.Int64
	pauseMu              sync.Mutex
	pauseUntil           time.Time
	manualOperations     int
	connectionGeneration atomic.Uint64
	blacklist            map[string]time.Time
	blacklistMu          sync.Mutex
	failMu               sync.Mutex
	consecutiveFails     int
	cooldownUntil        time.Time
	// postSwitchVerifyFn overrides the detached post-switch verification. Tests
	// that are not asserting on it inject a no-op; tests that are call
	// WaitBackground instead of racing it. nil means the real verification.
	postSwitchVerifyFn  func(ssid, bssid string, generation uint64)
	connectivityCheckFn func() bool
	connectivityProbeFn func() ConnectivityResult
	// Command/proof seams keep manager control-flow tests off the host network.
	runCommandFn    func(string, ...string) ([]byte, error)
	tollGateProbeFn func(string) bool
	now             func() time.Time
	portalMu        sync.Mutex
	// verifyWG tracks in-flight post-switch verification goroutines so
	// Stop() can wait them out (#1243): a leaked verifier outlives teardown
	// and touches the connector after its owner is gone.
	verifyWG           sync.WaitGroup
	stopOnce           sync.Once
	portalLogin        portalLoginEpisode
	tollGateGeneration atomic.Uint64
	// fallbackVerifyFn overrides the post-switch route+connectivity check for
	// the manual "stop peering" fallback. Tests use it; production leaves it nil.
	fallbackVerifyFn func() bool
	// #880: written by concurrent verifyPostSwitchConnectivity
	// goroutines (overlapping scan cycles spawn one per switch), read by
	// the Start loop — no shared lock, hence atomic.
	isTollGateConnection atomic.Bool
	DiscoveryLog         *DiscoveryLogger
	// apHealth runs on the fast-check tick under writerMu; nil keeps unit
	// tests and older callers unchanged until main wires the monitor.
	apHealth *APHealthMonitor
}

// SetAPHealthMonitor attaches the AP health watchdog. It is invoked from the
// connectivity tick under the writer lease, so a recovery radio reload never
// races a manual upstream operation.
func (um *UpstreamManager) SetAPHealthMonitor(m *APHealthMonitor) {
	um.apHealth = m
}

type ConfigReadResult struct {
	ResellerMode bool
}

func DefaultUpstreamManagerConfig() UpstreamManagerConfig {
	return UpstreamManagerConfig{
		PortalLoginWindow:      defaultPortalLoginWindow,
		ScanInterval:           300 * time.Second,
		FastCheck:              30 * time.Second,
		LostThreshold:          2,
		HysteresisDB:           12,
		SignalFloor:            -85,
		BlacklistTTL:           60 * time.Minute,
		EmergencyPenalty:       20,
		MaxConsecutiveFailures: 3,
		SwitchCooldown:         10 * time.Minute,
		StartupGracePeriod:     90 * time.Second,
		PostSwitchWait:         5 * time.Second,
		StartupSettle:          15 * time.Second,
		StartupRetryInterval:   10 * time.Second,
		StartupScanInterval:    10 * time.Second,
	}
}

func NewUpstreamManager(connector ConnectorInterface, scanner ScannerInterface, reseller ResellerModeChecker, config UpstreamManagerConfig) *UpstreamManager {
	if config.PortalLoginWindow <= 0 {
		config.PortalLoginWindow = defaultPortalLoginWindow
	}
	if config.ScanInterval == 0 {
		config.ScanInterval = 300 * time.Second
	}
	if config.FastCheck == 0 {
		config.FastCheck = 30 * time.Second
	}
	if config.LostThreshold == 0 {
		config.LostThreshold = 2
	}
	if config.HysteresisDB == 0 {
		config.HysteresisDB = 12
	}
	if config.SignalFloor == 0 {
		config.SignalFloor = -85
	}
	if config.BlacklistTTL == 0 {
		config.BlacklistTTL = 60 * time.Minute
	}
	if config.EmergencyPenalty == 0 {
		config.EmergencyPenalty = 20
	}
	if config.MaxConsecutiveFailures == 0 {
		config.MaxConsecutiveFailures = 3
	}
	if config.SwitchCooldown == 0 {
		config.SwitchCooldown = 10 * time.Minute
	}
	if config.StartupGracePeriod == 0 {
		config.StartupGracePeriod = 90 * time.Second
	}
	if config.PostSwitchWait == 0 {
		config.PostSwitchWait = 5 * time.Second
	}
	if config.StartupSettle == 0 {
		config.StartupSettle = 15 * time.Second
	}
	if config.TollGateLostThreshold == 0 {
		config.TollGateLostThreshold = 6
	}
	if config.StartupRetryInterval == 0 {
		config.StartupRetryInterval = 10 * time.Second
	}
	if config.StartupScanInterval == 0 {
		config.StartupScanInterval = 10 * time.Second
	}
	return &UpstreamManager{
		now:          time.Now,
		connector:    connector,
		scanner:      scanner,
		reseller:     reseller,
		config:       config,
		stopChan:     make(chan struct{}),
		blacklist:    make(map[string]time.Time),
		DiscoveryLog: NewDiscoveryLogger(""),
	}
}

func (um *UpstreamManager) startupConnectivityCheck() {
	startupGeneration := um.connectionGeneration.Load()
	activeSTA, err := um.connector.GetActiveSTA()
	if err != nil || activeSTA == nil {
		logger.WithError(err).Info("Startup check: no active STA, nothing to verify")
		return
	}

	staNetdev := activeSTA.Device
	if netdev, err := um.connector.GetSTANetdev(activeSTA.Name); err == nil && netdev != "" {
		staNetdev = netdev
	}

	logger.WithField("settle_seconds", um.config.StartupSettle.Seconds()).Info("Startup check: waiting for STA to settle")
	time.Sleep(um.config.StartupSettle)

	const startupRetries = 3
	connected := false
	for attempt := 1; attempt <= startupRetries; attempt++ {
		result := um.probeConnectivityForStartup(staNetdev)
		if um.connectionGeneration.Load() != startupGeneration || um.isPaused() {
			return
		}
		id := upstreamIdentity{generation: startupGeneration, iface: activeSTA.Name, ssid: activeSTA.SSID, bssid: um.getAssociatedBSSID(staNetdev)}
		disposition := um.observePortalLogin(id, um.isSTAAssociated(staNetdev), result)
		if disposition == portalHold || disposition == portalSuperseded || disposition == portalDeferred {
			return
		}
		if disposition == portalFallback {
			um.runScanCycleGeneration(startupGeneration, activeSTA.Name, activeSTA.SSID, id.bssid, 0, portalExpiredReason, false)
			return
		}
		if result.OK {
			connected = true
			break
		}
		if attempt == 1 {
			logger.Info("Startup check: no internet after settle, nudging netifd with ifup wwan")
			if !um.writerMu.TryLock() {
				return
			}
			if um.connectionGeneration.Load() != startupGeneration || um.isPaused() || um.portalLoginDisposition(startupGeneration) == portalHold {
				um.writerMu.Unlock()
				return
			}
			um.runCommand("ifup", "wwan")
			um.writerMu.Unlock()
		}
		if attempt < startupRetries {
			logger.WithFields(logrus.Fields{
				"attempt":   attempt,
				"remaining": startupRetries - attempt,
			}).Info("Startup check: no internet yet, retrying")
			time.Sleep(um.config.StartupRetryInterval)
		}
	}

	if connected {
		logger.WithField("ssid", activeSTA.SSID).Info("Startup check: active STA has internet, all good")
		return
	}

	logger.WithField("ssid", activeSTA.SSID).Warn("Startup check: active STA has no internet, triggering emergency scan")

	const startupScanRetries = 3
	switched := false
	for scanAttempt := 1; scanAttempt <= startupScanRetries; scanAttempt++ {
		if um.connectionGeneration.Load() != startupGeneration || um.isPaused() {
			return
		}
		generation := startupGeneration
		logger.WithFields(logrus.Fields{
			"attempt":   scanAttempt,
			"remaining": startupScanRetries - scanAttempt,
		}).Info("Startup check: scanning for alternative upstream")

		um.purgeBlacklist()
		networks, err := um.scanner.ScanAllRadios()
		if err != nil {
			logger.WithError(err).Warn("Startup check: scan failed")
			if scanAttempt < startupScanRetries {
				time.Sleep(um.config.StartupScanInterval)
			}
			continue
		}

		isReseller := um.isResellerModeActive()
		candidate, err := um.findCandidatesForGeneration(generation, networks, isReseller, true)
		if err != nil || candidate == nil {
			logger.Info("Startup check: no candidate found in scan")
			if scanAttempt < startupScanRetries {
				time.Sleep(um.config.StartupScanInterval)
			}
			continue
		}

		logger.WithFields(logrus.Fields{
			"ssid":   candidate.SSID,
			"signal": candidate.Signal,
		}).Info("Startup check: candidate found, switching")

		// The last pause/generation checks and the entire connector mutation
		// share the writer lease with manual operations.
		verifiedGeneration, switchErr := um.switchAutomatically(generation, activeSTA.Name, candidate)
		if errors.Is(switchErr, errSupersededOperation) || errors.Is(switchErr, errOperationBusy) {
			return
		}
		if switchErr != nil {
			if !um.applyAutomaticResult(verifiedGeneration, um.recordSwitchFailure) {
				return
			}
			startupGeneration = verifiedGeneration
			logger.WithError(switchErr).Warn("Startup check: switch failed")
			if scanAttempt < startupScanRetries {
				time.Sleep(um.config.StartupScanInterval)
			}
			continue
		}

		oldBSSID := um.getAssociatedBSSID(staNetdev)
		if !um.applyAutomaticResult(verifiedGeneration, func() {
			um.resetSwitchFailures()
			um.blacklistUpstream(activeSTA.SSID, oldBSSID)
		}) {
			return
		}
		um.spawnPostSwitchVerify(candidate.SSID, candidate.BSSID, verifiedGeneration)
		switched = true
		break
	}

	if !switched {
		logger.Warn("Startup check: no working upstream found after all scan retries, deferring to main loop")
	}
}

func (um *UpstreamManager) probeConnectivityForStartup(staDevice string) ConnectivityResult {
	// Preserve the existing startup/periodic Boolean-hook precedence.
	if um.connectivityCheckFn != nil {
		if um.connectivityCheckFn() {
			return ConnectivityResult{OK: true, Reason: "ok"}
		}
		return ConnectivityResult{Reason: "probe"}
	}
	return um.probeConnectivity(staDevice)
}

func (um *UpstreamManager) checkConnectivityForStartup(staDevice string) bool {
	return um.probeConnectivityForStartup(staDevice).OK
}

func (um *UpstreamManager) Start(ctx context.Context) {
	logger.Info("Starting upstream manager")

	if um.DiscoveryLog != nil {
		if err := um.DiscoveryLog.LoadExistingLog(); err != nil {
			logger.WithError(err).Warn("Failed to load discovery log on startup")
		}
	}

	um.maintainAutomatically(func() {
		if err := um.connector.EnsureRadiosEnabled(); err != nil {
			logger.WithError(err).Warn("Failed to ensure radios enabled on startup")
		}
		if err := um.connector.EnsureWWANSetup(); err != nil {
			logger.WithError(err).Warn("Failed to ensure wwan setup on startup")
		}
		if err := um.connector.CleanupStaleSTAs(); err != nil {
			logger.WithError(err).Warn("Failed to cleanup stale STAs on startup")
		}
	})

	um.startupConnectivityCheck()

	startupGraceEnd := time.Now().Add(um.config.StartupGracePeriod)
	logger.WithField("grace_seconds", um.config.StartupGracePeriod.Seconds()).Info("Startup grace period active")

	state := upstreamLoopState{}

	ticker := time.NewTicker(um.config.FastCheck)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			logger.Info("Upstream manager shutting down (context cancelled)")
			return
		case <-um.stopChan:
			logger.Info("Upstream manager shutting down (stop requested)")
			return
		case <-ticker.C:
		}

		um.tickCount.Add(1)
		um.runConnectivityTick(startupGraceEnd, &state)
	}
}

func (um *UpstreamManager) Stop() {
	um.stopOnce.Do(func() { close(um.stopChan) })
	// Wait out in-flight post-switch verification goroutines (#1243): they
	// call connector methods whose owner may otherwise already be gone. The
	// verifiers are bounded by their own probe budgets, so this wait is too.
	um.verifyWG.Wait()
}

func (um *UpstreamManager) PauseConnectivityChecks(d time.Duration) {
	um.pauseMu.Lock()
	um.pauseUntil = time.Now().Add(d)
	um.pauseMu.Unlock()
	logger.WithField("duration", d).Info("Pausing connectivity checks")
}

// LoopTicks counts fast-check iterations, including declined write opportunities.
// It observes liveness without invoking a radio-mutating connector method.
func (um *UpstreamManager) LoopTicks() int64 { return um.tickCount.Load() }

// BeginManualOperation opens a nested pause scope and invalidates observations.
// It grants no writer ownership. Radio-mutating handlers use BeginManualWriter.
func (um *UpstreamManager) BeginManualOperation() {
	um.pauseMu.Lock()
	um.manualOperations++
	um.connectionGeneration.Add(1)
	um.pauseMu.Unlock()
}

// EndManualOperation releases one manual operation without shortening a pause.
func (um *UpstreamManager) EndManualOperation() {
	um.pauseMu.Lock()
	if um.manualOperations > 0 {
		um.manualOperations--
	}
	um.pauseMu.Unlock()
}

// ClearSavedNetworkFailure accepts fresh evidence from a successful manual join.
// Preserve failures for other BSSIDs advertising the same SSID.
func (um *UpstreamManager) ClearSavedNetworkFailure(ssid, bssid string) {
	um.blacklistMu.Lock()
	delete(um.blacklist, blacklistKey(ssid, bssid))
	um.blacklistMu.Unlock()
}

func (um *UpstreamManager) nextConnectionGeneration() uint64 {
	um.pauseMu.Lock()
	defer um.pauseMu.Unlock()
	return um.connectionGeneration.Add(1)
}

func (um *UpstreamManager) isPaused() bool {
	um.pauseMu.Lock()
	paused := um.manualOperations > 0 || time.Now().Before(um.pauseUntil)
	um.pauseMu.Unlock()
	return paused
}

func (um *UpstreamManager) isInCooldown() bool {
	um.failMu.Lock()
	cooldown := time.Now().Before(um.cooldownUntil)
	um.failMu.Unlock()
	return cooldown
}

func (um *UpstreamManager) recordSwitchFailure() {
	um.failMu.Lock()
	um.consecutiveFails++
	if um.consecutiveFails >= um.config.MaxConsecutiveFailures {
		um.cooldownUntil = time.Now().Add(um.config.SwitchCooldown)
		logger.WithFields(logrus.Fields{
			"failures":         um.consecutiveFails,
			"cooldown_minutes": um.config.SwitchCooldown.Minutes(),
		}).Warn("Circuit breaker triggered: entering cooldown")
	}
	um.failMu.Unlock()
}

func (um *UpstreamManager) resetSwitchFailures() {
	um.failMu.Lock()
	if um.consecutiveFails > 0 {
		um.consecutiveFails = 0
		um.cooldownUntil = time.Time{}
		logger.Info("Switch failure counter reset")
	}
	um.failMu.Unlock()
}

// blacklistUpstream records that a specific upstream has no internet. The key
// is the BSSID when known: one SSID can be served by several BSSIDs across
// different upstream networks (some routed to the internet, some captive or
// isolated), and blacklisting the whole SSID would also exclude a working
// BSSID of the same name — which is exactly how a router gets stuck retrying
// the wrong AP. Falls back to the SSID only when no BSSID is available.
func (um *UpstreamManager) blacklistUpstream(ssid, bssid string) {
	key := blacklistKey(ssid, bssid)
	um.blacklistMu.Lock()
	um.blacklist[key] = time.Now()
	um.blacklistMu.Unlock()
	logger.WithFields(logrus.Fields{"ssid": ssid, "bssid": bssid}).Info("Blacklisted upstream (no internet)")
}

func (um *UpstreamManager) isBlacklisted(ssid, bssid string) bool {
	key := blacklistKey(ssid, bssid)
	um.blacklistMu.Lock()
	t, exists := um.blacklist[key]
	um.blacklistMu.Unlock()
	if !exists {
		return false
	}
	return time.Since(t) < um.config.BlacklistTTL
}

func blacklistKey(ssid, bssid string) string {
	if b := strings.TrimSpace(bssid); b != "" {
		return strings.ToLower(b)
	}
	return ssid
}

func (um *UpstreamManager) purgeBlacklist() {
	um.blacklistMu.Lock()
	now := time.Now()
	for key, t := range um.blacklist {
		if now.Sub(t) >= um.config.BlacklistTTL {
			delete(um.blacklist, key)
			logger.WithField("key", key).Debug("Purged expired blacklist entry")
		}
	}
	um.blacklistMu.Unlock()
}

func (um *UpstreamManager) isResellerModeActive() bool {
	if um.reseller == nil {
		return false
	}
	return um.reseller.IsResellerModeActive()
}

func (um *UpstreamManager) runScanCycle(activeIface, activeSSID, activeBSSID string, currentSignal int, reason string, isReseller bool) {
	um.runScanCycleGeneration(um.connectionGeneration.Load(), activeIface, activeSSID, activeBSSID, currentSignal, reason, isReseller)
}

func (um *UpstreamManager) runScanCycleGeneration(generation uint64, activeIface, activeSSID, activeBSSID string, currentSignal int, reason string, isReseller bool) {
	disposition := um.portalLoginDisposition(generation)
	if disposition == portalHold || disposition == portalSuperseded {
		return
	}
	if disposition == portalFallback {
		reason = portalExpiredReason
	}
	// The request remains saved-only even if another probe restores Internet
	// and clears the episode while the scan is in flight.
	if reason == portalExpiredReason {
		isReseller = false
	}
	if um.isPaused() {
		if reason == portalExpiredReason {
			um.portalFallbackDeferred("manual-pause")
		}
		return
	}
	if um.isInCooldown() {
		if reason == portalExpiredReason {
			um.portalFallbackDeferred("cooldown")
		}
		logger.WithField("reason", reason).Info("In cooldown period, skipping scan cycle")
		return
	}

	um.purgeBlacklist()

	networks, err := um.scanner.ScanAllRadios()
	if err != nil {
		logger.WithError(err).Warn("Scan failed, retrying next cycle")
		return
	}

	if um.DiscoveryLog != nil {
		um.DiscoveryLog.LogScan(networks)
	}

	isEmergency := reason == "emergency" || reason == portalExpiredReason

	candidate, err := um.findCandidatesForGeneration(generation, networks, isReseller, isEmergency)
	if err != nil || candidate == nil {
		if reason == portalExpiredReason {
			um.portalFallbackDeferred("no-saved-candidate-or-writer-busy")
		}
		logger.WithField("reason", reason).Info("No known upstream candidates available")
		return
	}

	logger.WithFields(logrus.Fields{
		"ssid":   candidate.SSID,
		"signal": candidate.Signal,
		"reason": reason,
	}).Info("Best candidate found")

	if um.portalLoginDisposition(generation) == portalFallback {
		isEmergency = true
	}
	shouldSwitch := false

	if activeIface == "" {
		shouldSwitch = true
		logger.WithField("reason", reason).Info("No active upstream, connecting")
	} else if isEmergency {
		shouldSwitch = true
		logger.Info("Internet unavailable; trying another known upstream")
	} else if currentSignal == 0 {
		shouldSwitch = true
		logger.WithField("reason", reason).Info("Active upstream not associated")
	} else if currentSignal < um.config.SignalFloor {
		shouldSwitch = true
		logger.WithFields(logrus.Fields{
			"signal": currentSignal,
			"floor":  um.config.SignalFloor,
		}).Info("Active signal below floor")
	} else {
		diff := candidate.Signal - currentSignal
		if diff >= um.config.HysteresisDB {
			shouldSwitch = true
			logger.WithFields(logrus.Fields{
				"diff": diff,
			}).Info("Candidate significantly stronger")
		}
	}

	if shouldSwitch {
		// Re-check after the scan: a manual upstream operation may have
		// taken the pause while this cycle was scanning (scans take
		// seconds). A cycle that started before the pause must still
		// decline to switch once one is in force — #880.
		if um.isPaused() {
			logger.WithFields(logrus.Fields{
				"ssid":   candidate.SSID,
				"reason": reason,
			}).Info("Declining switch: connectivity checks paused mid-cycle (manual upstream operation in flight)")
			return
		}
		verifiedGeneration, switchErr := um.switchAutomatically(generation, activeIface, candidate)
		if errors.Is(switchErr, errSupersededOperation) || errors.Is(switchErr, errOperationBusy) {
			return // Declined work is not a failed connection or cooldown event.
		}
		if switchErr != nil {
			logger.WithError(switchErr).Warn("Failed to switch upstream")
			um.applyAutomaticResult(verifiedGeneration, um.recordSwitchFailure)
		} else {
			if !um.applyAutomaticResult(verifiedGeneration, func() {
				um.resetSwitchFailures()
				if isEmergency && activeSSID != "" {
					um.blacklistUpstream(activeSSID, activeBSSID)
				}
			}) {
				return
			}
			um.spawnPostSwitchVerify(candidate.SSID, candidate.BSSID, verifiedGeneration)
		}
	}
}

// spawnPostSwitchVerify starts the detached post-switch check and tracks it.
func (um *UpstreamManager) spawnPostSwitchVerify(ssid, bssid string, generation uint64) {
	verify := um.postSwitchVerifyFn
	if verify == nil {
		verify = um.verifyPostSwitchConnectivity
	}
	um.verifyWG.Add(1)
	go func() {
		defer um.verifyWG.Done()
		verify(ssid, bssid, generation)
	}()
}

// WaitBackground blocks until detached post-switch verification has finished.
// Production never calls it; tests use it so the check is observed rather than
// raced, and so it cannot outlive the test that started it.
func (um *UpstreamManager) WaitBackground() { um.verifyWG.Wait() }

func (um *UpstreamManager) waitForDefaultRoute(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, err := um.runCommand("ip", "route", "show", "default")
		routeOutput := string(out)
		if err == nil && strings.Contains(routeOutput, " via ") {
			logger.WithField("route", strings.TrimSpace(routeOutput)).Debug("Post-switch: default route found")
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	logger.WithField("timeout", timeout).Warn("Post-switch: timed out waiting for default route")
	return false
}

// waitForPostSwitchConnectivity allows route/DNS convergence after DHCP.
// Each existing probe remains responsible for bounding its own network calls.
func waitForPostSwitchConnectivity(probe func() ConnectivityResult, current func() bool, budget, interval time.Duration) ConnectivityResult {
	return waitForPostSwitchConnectivityUntil(probe, current, nil, budget, interval)
}

func waitForPostSwitchConnectivityUntil(probe func() ConnectivityResult, current func() bool, stop func(ConnectivityResult) bool, budget, interval time.Duration) ConnectivityResult {
	if interval <= 0 {
		interval = time.Second
	}
	deadline := time.Now().Add(budget)
	for {
		if !current() {
			return ConnectivityResult{Reason: "superseded"}
		}
		result := probe()
		if !current() {
			return ConnectivityResult{Reason: "superseded"}
		}
		if result.OK || (stop != nil && stop(result)) {
			return result
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return result
		}
		delay := interval
		if remaining < delay {
			delay = remaining
		}
		time.Sleep(delay)
	}
}

func (um *UpstreamManager) verifyPostSwitchConnectivity(ssid string, bssid string, generation uint64) {
	current := func() bool { return um.connectionGeneration.Load() == generation }
	if !current() {
		return
	}
	logger.WithField("ssid", ssid).Info("Post-switch: verifying connectivity")
	if um.waitForDefaultRoute(30 * time.Second) {
		if um.probeTollGateGateway(bssid) {
			if !current() {
				return
			}
			um.applyVerification(generation, func() {
				um.isTollGateConnection.Store(true)
				um.tollGateGeneration.Store(generation)
				um.observePortalLoginUnderWriter(upstreamIdentity{generation: generation}, true, ConnectivityResult{OK: true})
				logger.WithField("ssid", ssid).Info("Post-switch: TollGate detected, skipping internet blacklist check")
			})
			return
		}
	}

	if !current() {
		return
	}
	active, err := um.connector.GetActiveSTA()
	if err != nil || active == nil || active.SSID != ssid {
		return
	}
	device := active.Device
	if netdev, err := um.connector.GetSTANetdev(active.Name); err == nil && netdev != "" {
		device = netdev
	}
	id := upstreamIdentity{generation: generation, iface: active.Name, ssid: ssid, bssid: bssid}
	disposition := portalOrdinary
	associated := false
	result := waitForPostSwitchConnectivityUntil(func() ConnectivityResult {
		result := um.probeConnectivity(device)
		associated = um.isSTAAssociated(device)
		disposition = um.observePortalLogin(id, associated, result)
		return result
	}, current, func(ConnectivityResult) bool {
		return disposition == portalHold || disposition == portalSuperseded || disposition == portalDeferred
	}, 30*time.Second, um.config.PostSwitchWait)
	um.publishInternetVerification(id, associated, result, disposition)
}

func (um *UpstreamManager) publishInternetVerification(id upstreamIdentity, associated bool, result ConnectivityResult, disposition portalDisposition) {
	um.applyVerification(id.generation, func() {
		um.isTollGateConnection.Store(false)
		// Preserve evidence deferred by an in-flight owner, using the same
		// already-obtained result once this publication owns the writer.
		if disposition == portalDeferred {
			disposition = um.observePortalLoginUnderWriter(id, associated, result)
		}
		// A later transient failure must not erase portal evidence observed
		// by an earlier callback or by the main loop.
		if um.portalLoginDisposition(id.generation) == portalHold || disposition == portalSuperseded {
			return
		}
		if !result.OK {
			um.blacklistUpstream(id.ssid, id.bssid)
			logger.WithFields(logrus.Fields{
				"ssid":   id.ssid,
				"bssid":  id.bssid,
				"reason": result.Reason,
			}).Warn("Blacklisted new upstream: no internet after switch")
		} else {
			logger.WithField("ssid", id.ssid).Info("Post-switch connectivity verified")
		}
	})
}

func (um *UpstreamManager) probeTollGateGateway(bssid string) bool {
	if um.tollGateProbeFn != nil {
		return um.tollGateProbeFn(bssid)
	}
	out, err := um.runCommand("ip", "route", "show", "default")
	if err != nil {
		return false
	}

	fields := strings.Fields(string(out))
	gatewayIP := ""
	for i, f := range fields {
		if f == "via" && i+1 < len(fields) {
			gatewayIP = fields[i+1]
			break
		}
	}
	if gatewayIP == "" {
		return false
	}

	result := SpeedProbe(gatewayIP)

	if um.DiscoveryLog != nil && bssid != "" {
		um.DiscoveryLog.LogProbe(bssid, result)
	}

	return result.Reachable && result.ResponseBytes > 0
}

// FallbackToKnownGoodNonTollGate stops peering by switching to the best
// known, non-blacklisted, non-TollGate upstream. It verifies connectivity after
// each switch and tries the next candidate on failure. If none passes, the
// original peer is restored and an error is returned — the router never goes
// silently offline because "stop peering" was pressed.
func (um *UpstreamManager) FallbackToKnownGoodNonTollGate() (string, error) {
	writer := um.BeginManualWriter()
	defer writer.End()

	sections, err := um.connector.GetSTASections()
	if err != nil {
		return "", fmt.Errorf("list known upstreams: %w", err)
	}
	networks, _ := um.scanner.ScanAllRadios()
	bySSID := make(map[string]NetworkInfo)
	for _, n := range networks {
		prev, ok := bySSID[n.SSID]
		if !ok || n.Signal > prev.Signal {
			bySSID[n.SSID] = n
		}
	}

	type fallbackCandidate struct {
		section STASection
		net     NetworkInfo
		signal  int
	}
	candidates := make([]fallbackCandidate, 0)
	for _, section := range sections {
		if !section.Disabled || section.SSID == "" {
			continue
		}
		if hasTollGateSSID(section.SSID) || strings.HasPrefix(strings.TrimSpace(section.SSID), "Private-") {
			continue
		}
		net, ok := bySSID[section.SSID]
		if !ok {
			net = NetworkInfo{SSID: section.SSID, Radio: section.Device, Signal: -999}
		}
		if um.isBlacklisted(section.SSID, net.BSSID) {
			continue
		}
		if !um.consentAllows(net) {
			continue
		}
		candidates = append(candidates, fallbackCandidate{section: section, net: net, signal: net.Signal})
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no known good non-TollGate upstream; staying on the current peer")
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].signal > candidates[j].signal })

	original, _ := um.connector.GetActiveSTA()
	for _, candidate := range candidates {
		activeIface := ""
		if active, err := um.connector.GetActiveSTA(); err == nil && active != nil {
			activeIface = active.Name
		}
		if err := um.connector.SwitchUpstream(activeIface, candidate.section.Name, candidate.section.SSID, candidate.net.BSSID); err != nil {
			um.blacklistUpstream(candidate.section.SSID, candidate.net.BSSID)
			continue
		}
		verified := false
		if um.fallbackVerifyFn != nil {
			verified = um.fallbackVerifyFn()
		} else {
			verified = um.waitForDefaultRoute(30*time.Second) && um.CheckConnectivity()
		}
		if verified {
			return candidate.section.SSID, nil
		}
		um.blacklistUpstream(candidate.section.SSID, candidate.net.BSSID)
	}

	if original != nil {
		_ = um.connector.SwitchUpstream("", original.Name, original.SSID, "")
	}
	return "", fmt.Errorf("no known good non-TollGate upstream passed the connectivity check; restored the current peer")
}

func (um *UpstreamManager) findCandidates(networks []NetworkInfo, isReseller bool, isEmergency bool) (*Candidate, error) {
	if isReseller {
		return um.findResellerCandidates(networks, isEmergency)
	}
	return um.findKnownCandidates(networks)
}

func (um *UpstreamManager) findKnownCandidates(networks []NetworkInfo) (*Candidate, error) {
	sections, err := um.connector.GetSTASections()
	if err != nil {
		return nil, err
	}

	knownSSIDs := make(map[string]string)
	for _, section := range sections {
		if section.Disabled {
			knownSSIDs[section.SSID] = section.Name
		}
	}

	if len(knownSSIDs) == 0 {
		return nil, fmt.Errorf("no known upstreams")
	}

	var best *Candidate
	for _, net := range networks {
		ifaceName, ok := knownSSIDs[net.SSID]
		if !ok {
			continue
		}
		if !um.consentAllows(net) {
			continue
		}
		if um.isBlacklisted(net.SSID, net.BSSID) {
			continue
		}
		if best == nil || net.Signal > best.Signal {
			best = &Candidate{
				BSSID:     net.BSSID,
				Signal:    net.Signal,
				Radio:     net.Radio,
				IfaceName: ifaceName,
				SSID:      net.SSID,
			}
		}
	}

	return best, nil
}

func (um *UpstreamManager) findResellerCandidates(networks []NetworkInfo, isEmergency bool) (*Candidate, error) {
	sections, _ := um.connector.GetSTASections()
	existingSTAs := make(map[string]string)
	disabledSTAs := make(map[string]string)
	activeSSID := ""
	for _, section := range sections {
		existingSTAs[section.SSID] = section.Name
		if section.Disabled {
			disabledSTAs[section.SSID] = section.Name
		} else {
			activeSSID = section.SSID
		}
	}

	type scoredCandidate struct {
		candidate *Candidate
		score     int
	}

	var best *scoredCandidate

	for _, net := range networks {
		if net.SSID == activeSSID {
			continue
		}
		if um.isBlacklisted(net.SSID, net.BSSID) {
			continue
		}
		if !um.consentAllows(net) {
			continue
		}

		ifaceName, isExisting := existingSTAs[net.SSID]

		isTollGate := hasTollGateSSID(net.SSID)

		if isTollGate {
			enc := strings.ToLower(net.Encryption)
			if enc != "" && enc != "none" && enc != "open" {
				continue
			}
			if !isExisting {
				radio, err := um.scanner.FindBestRadioForSSID(net.SSID, networks)
				if err != nil {
					logger.WithFields(logrus.Fields{
						"ssid":  net.SSID,
						"error": err,
					}).Debug("No radio found for TollGate SSID")
					continue
				}
				iface, err := um.connector.FindOrCreateSTAForSSID(net.SSID, "", "none", radio)
				if err != nil {
					logger.WithError(err).Warn("Failed to create STA for TollGate SSID")
					continue
				}
				ifaceName = iface
				logger.WithFields(logrus.Fields{
					"ssid":   net.SSID,
					"iface":  ifaceName,
					"radio":  radio,
					"signal": net.Signal,
				}).Info("Created STA for TollGate candidate")
			}
		} else if _, isDisabled := disabledSTAs[net.SSID]; !isDisabled {
			continue
		}

		score := net.Signal
		if isEmergency && isTollGate {
			score -= um.config.EmergencyPenalty
			logger.WithFields(logrus.Fields{
				"ssid":     net.SSID,
				"original": net.Signal,
				"score":    score,
			}).Debug("Penalizing TollGate during emergency scan")
		}

		if best == nil || score > best.score {
			best = &scoredCandidate{
				candidate: &Candidate{
					BSSID:     net.BSSID,
					Signal:    net.Signal,
					Radio:     net.Radio,
					IfaceName: ifaceName,
					SSID:      net.SSID,
				},
				score: score,
			}
		}
	}

	if best == nil {
		return nil, fmt.Errorf("no candidates found (TollGate or known fallback)")
	}
	return best.candidate, nil
}

// probeConnectivity runs the layered internet probe, honoring the injectable
// hooks used by tests. staDevice may be empty when the caller only wants the
// reachability check without an association gate.
func (um *UpstreamManager) probeConnectivity(staDevice string) ConnectivityResult {
	if um.connectivityProbeFn != nil {
		return um.connectivityProbeFn()
	}
	if um.connectivityCheckFn != nil {
		if um.connectivityCheckFn() {
			return ConnectivityResult{OK: true, Reason: "ok"}
		}
		return ConnectivityResult{OK: false, Reason: "probe"}
	}
	if staDevice != "" && !um.isSTAAssociated(staDevice) {
		return ConnectivityResult{OK: false, Reason: "not-associated"}
	}
	return probeUpstreamInternet()
}

func (um *UpstreamManager) checkConnectivity(staDevice string) bool {
	return um.probeConnectivity(staDevice).OK
}

func (um *UpstreamManager) CheckConnectivity() bool {
	return um.probeConnectivity("").OK
}

func (um *UpstreamManager) isSTAAssociated(staDevice string) bool {
	if staDevice == "" {
		return false
	}
	out, err := um.runCommand("iwinfo", staDevice, "info")
	if err != nil {
		return false
	}
	output := string(out)
	return strings.Contains(output, "Access Point:") || strings.Contains(output, "Associated with")
}

// getAssociatedBSSID returns the BSSID the STA is currently associated with,
// or "" when it cannot be determined. The manager blacklists the exact
// upstream that failed rather than the whole SSID, so it must know which
// BSSID it was on — one SSID can be served by several BSSIDs across different
// upstream networks.
func (um *UpstreamManager) getAssociatedBSSID(staDevice string) string {
	if staDevice == "" {
		return ""
	}
	out, err := um.runCommand("iwinfo", staDevice, "info")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Access Point:") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "Access Point:"))
		}
	}
	return ""
}

func (um *UpstreamManager) getCurrentSignal(staDevice string) (int, error) {
	if staDevice == "" {
		return 0, fmt.Errorf("no STA device")
	}

	out, err := um.runCommand("iwinfo", staDevice, "assoclist")
	if err == nil {
		lines := strings.Split(string(out), "\n")
		if len(lines) > 0 {
			fields := strings.Fields(lines[0])
			for i, f := range fields {
				if f == "dBm" && i > 0 {
					var sig int
					if _, err := fmt.Sscanf(fields[i-1], "%d", &sig); err == nil {
						return sig, nil
					}
				}
			}
		}
	}

	out, err = um.runCommand("iwinfo", staDevice, "info")
	if err != nil {
		return 0, fmt.Errorf("failed to get signal from iwinfo info")
	}

	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "Signal:") {
			fields := strings.Fields(line)
			for i, f := range fields {
				if f == "Signal:" && i+1 < len(fields) {
					sigStr := strings.TrimSuffix(fields[i+1], "dBm")
					var sig int
					if _, err := fmt.Sscanf(sigStr, "%d", &sig); err == nil {
						return sig, nil
					}
				}
			}
		}
	}

	return 0, fmt.Errorf("could not determine signal strength")
}

func (um *UpstreamManager) runCommand(name string, args ...string) ([]byte, error) {
	if um.runCommandFn != nil {
		return um.runCommandFn(name, args...)
	}
	return exec.Command(name, args...).Output()
}
