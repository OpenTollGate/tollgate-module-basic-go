package upstream_session_manager

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	merchant_types "github.com/OpenTollGate/tollgate-module-basic-go/src/merchant_types"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollgate_protocol"
	"github.com/nbd-wtf/go-nostr"
	"github.com/sirupsen/logrus"
)

// Module-level logger with pre-configured module field
var logger = logrus.WithField("module", "upstream_session_manager")

type Gateway struct {
	InterfaceName string
	MacAddress    string
	GatewayIP     string
	Session       *UpstreamSession
	// portalTriggered enforces workaround TW-1's once-per-gateway-per-process
	// invocation contract (#768); guarded by mu like Session.
	portalTriggered bool
	mu              sync.RWMutex
}

type UpstreamSessionManager struct {
	configManager    *config_manager.ConfigManager
	merchantProvider merchant_types.MerchantProvider
	gateways         map[string]*Gateway
	tollGateProber   TollGateProber
	recorder         SessionRecorder
	mu               sync.RWMutex
}

// NewUpstreamSessionManager creates a new upstream_session_manager instance.
// recorder may be nil; it only observes sessions and never gates payments.
func NewUpstreamSessionManager(configManager *config_manager.ConfigManager, merchantProvider merchant_types.MerchantProvider, recorder SessionRecorder) (UpstreamSessionManagerInterface, error) {
	if merchantProvider == nil {
		return nil, fmt.Errorf("merchantProvider is nil")
	}
	config := configManager.GetConfig()
	if config == nil {
		return nil, fmt.Errorf("config is nil")
	}

	// Create TollGateProber
	tollGateProber := NewTollGateProber(&config.UpstreamDetector)

	usm := &UpstreamSessionManager{
		configManager:    configManager,
		merchantProvider: merchantProvider,
		gateways:         make(map[string]*Gateway),
		tollGateProber:   tollGateProber,
		recorder:         recorder,
	}

	logger.Info("UpstreamSessionManager initialized successfully")
	return usm, nil
}

// HandleGatewayConnected is called when upstream_detector discovers a gateway
func (c *UpstreamSessionManager) HandleGatewayConnected(interfaceName, macAddress, gatewayIP string) error {
	c.mu.Lock()

	// Get or create gateway entry
	gateway, exists := c.gateways[gatewayIP]
	if !exists {
		gateway = &Gateway{
			InterfaceName: interfaceName,
			MacAddress:    macAddress,
			GatewayIP:     gatewayIP,
			Session:       nil,
		}
		c.gateways[gatewayIP] = gateway
		logger.WithFields(logrus.Fields{
			"gateway":   gatewayIP,
			"interface": interfaceName,
		}).Info("📝 New gateway discovered")
	}

	// Check if already has session
	if gateway.Session != nil {
		logger.WithField("gateway", gatewayIP).Debug("Gateway already has active session")
		c.mu.Unlock()
		return nil
	}

	c.mu.Unlock()

	logger.WithFields(logrus.Fields{
		"gateway":   gatewayIP,
		"interface": interfaceName,
	}).Info("🔍 Checking if gateway is a TollGate")

	// Check if it's a TollGate
	event, err := c.getUpstreamAdvertisement(gatewayIP, interfaceName)
	if err != nil {
		logger.WithFields(logrus.Fields{
			"gateway": gatewayIP,
			"error":   err,
		}).Debug("Not a TollGate or probe failed")
		return err
	}

	// Extract advertisement info
	adInfo, err := tollgate_protocol.ExtractAdvertisementInfo(event)
	if err != nil {
		logger.WithFields(logrus.Fields{
			"gateway": gatewayIP,
			"error":   err,
		}).Error("Failed to extract advertisement information")
		return err
	}

	// Workaround TW-1 (#768): the upstream portal trigger fires only now —
	// after the advertisement validated — and only once per gateway per
	// process. Firing it from the probe path poked gateway:80 for any HTTP
	// 200 on :2121, every 30 s detector tick, including gateways whose
	// advertisement was then rejected (the rc1 bench-verify repro).
	gateway.mu.Lock()
	firstAdoption := !gateway.portalTriggered
	gateway.portalTriggered = true
	gateway.mu.Unlock()
	if firstAdoption {
		go func() {
			if err := c.tollGateProber.TriggerCaptivePortalSession(context.Background(), gatewayIP); err != nil {
				logger.WithFields(logrus.Fields{
					"gateway": gatewayIP,
					"error":   err,
				}).Debug("Captive portal trigger failed (non-critical)")
			}
		}()
	}

	// A validated advertisement is the point at which this upstream becomes
	// known to the reputation history. The recorder is passive.
	if c.recorder != nil {
		c.recorder.UpstreamSeen(event.PubKey, gatewayIP, time.Now().UTC())
	}

	// Create session - it handles everything (pricing selection, payments, tracking)
	session, err := NewUpstreamSession(
		gatewayIP,
		interfaceName,
		event,
		adInfo,
		c.configManager,
		c.merchantProvider,
		c.recorder,
	)
	if err != nil {
		logger.WithFields(logrus.Fields{
			"gateway": gatewayIP,
			"error":   err,
		}).Error("Failed to create session")
		return err
	}

	// Store session in gateway
	gateway.mu.Lock()
	gateway.Session = session
	gateway.mu.Unlock()

	logger.WithFields(logrus.Fields{
		"gateway": gatewayIP,
		"metric":  adInfo.Metric,
	}).Info("✅ Session created and tracking started")

	return nil
}

// HandleDisconnect handles network interface disconnection
func (c *UpstreamSessionManager) HandleDisconnect(interfaceName string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	disconnectedCount := 0

	// Find and stop sessions on this interface
	for gatewayIP, gateway := range c.gateways {
		if gateway.InterfaceName == interfaceName && gateway.Session != nil {
			gateway.Session.stop("disconnect")
			gateway.Session = nil
			disconnectedCount++

			logger.WithFields(logrus.Fields{
				"gateway":   gatewayIP,
				"interface": interfaceName,
			}).Info("❌ Session terminated due to interface disconnect")
		}
	}

	if disconnectedCount > 0 {
		logger.WithFields(logrus.Fields{
			"interface": interfaceName,
			"count":     disconnectedCount,
		}).Info("❌ Interface disconnected, sessions cleaned up")
	} else {
		logger.WithField("interface", interfaceName).Info("⬇️ Interface disconnected (no active sessions)")
	}

	return nil
}

// GetActiveSessions returns all currently active sessions
func (c *UpstreamSessionManager) GetActiveSessions() map[string]*UpstreamSession {
	c.mu.RLock()
	defer c.mu.RUnlock()

	result := make(map[string]*UpstreamSession)
	for gatewayIP, gateway := range c.gateways {
		if gateway.Session != nil && gateway.Session.Status == SessionActive {
			result[gatewayIP] = gateway.Session
		}
	}
	return result
}

// ForwardFirstProof forwards a customer's entire first proof to the given
// upstream gateway (reseller cold start, #239). It returns the granted
// allotment once the upstream session is established.
func (c *UpstreamSessionManager) ForwardFirstProof(gatewayIP, token string) (uint64, error) {
	c.mu.RLock()
	gateway, exists := c.gateways[gatewayIP]
	c.mu.RUnlock()

	if !exists || gateway == nil {
		return 0, fmt.Errorf("no such upstream gateway: %s", gatewayIP)
	}

	gateway.mu.RLock()
	session := gateway.Session
	gateway.mu.RUnlock()

	if session == nil {
		return 0, fmt.Errorf("upstream gateway %s has no session yet", gatewayIP)
	}

	return session.ForwardFirstProof(token)
}

// GetBootstrapStatus returns the bootstrap state of every tracked gateway's
// session, keyed by gateway IP. Phase 2b/3 of #239 surface this as
// `bootstrap_phase`.
func (c *UpstreamSessionManager) GetBootstrapStatus() BootstrapStatusSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()

	result := make(BootstrapStatusSnapshot, len(c.gateways))
	for gatewayIP, gateway := range c.gateways {
		gateway.mu.RLock()
		session := gateway.Session
		gateway.mu.RUnlock()
		if session == nil {
			continue
		}
		result[gatewayIP] = session.BootstrapStatus()
	}
	return result
}

// getUpstreamAdvertisement fetches and validates the TollGate advertisement from a gateway
func (c *UpstreamSessionManager) getUpstreamAdvertisement(gatewayIP, interfaceName string) (*nostr.Event, error) {
	ctx := context.Background()

	// Probe gateway
	data, err := c.tollGateProber.ProbeGatewayWithContext(ctx, interfaceName, gatewayIP)
	if err != nil {
		return nil, fmt.Errorf("failed to probe gateway: %w", err)
	}

	// Validate advertisement
	event, err := tollgate_protocol.ValidateAdvertisementFromBytes(data)
	if err != nil {
		return nil, fmt.Errorf("invalid advertisement: %w", err)
	}

	return event, nil
}

// Stop stops the upstream_session_manager and cleans up resources
func (c *UpstreamSessionManager) Stop() error {
	logger.Info("Stopping UpstreamSessionManager")

	// Stop all sessions
	c.mu.Lock()
	for _, gateway := range c.gateways {
		if gateway.Session != nil {
			gateway.Session.Stop()
		}
	}
	c.gateways = make(map[string]*Gateway)
	c.mu.Unlock()

	logger.Info("UpstreamSessionManager stopped")
	return nil
}

// PeeringStatus snapshots every tracked upstream peer session for the admin
// board. The signed advertisement remains the authority for price and mint;
// this is read-only presentation data.
func (c *UpstreamSessionManager) PeeringStatus() []PeeringStatus {
	c.mu.RLock()
	gateways := make([]*Gateway, 0, len(c.gateways))
	for _, gateway := range c.gateways {
		gateways = append(gateways, gateway)
	}
	c.mu.RUnlock()

	result := make([]PeeringStatus, 0, len(gateways))
	for _, gateway := range gateways {
		gateway.mu.RLock()
		session := gateway.Session
		gateway.mu.RUnlock()
		if session == nil {
			continue
		}

		session.paymentMu.Lock()
		status := PeeringStatus{
			GatewayIP:      gateway.GatewayIP,
			InterfaceName:  gateway.InterfaceName,
			TotalAllotment: session.TotalAllotment,
			TotalSpent:     session.TotalSpent,
			Status:         peeringSessionStatus(session.Status),
		}
		if session.Advertisement != nil {
			status.Pubkey = session.Advertisement.PubKey
		}
		if session.AdvertisementInfo != nil {
			status.Metric = session.AdvertisementInfo.Metric
			status.StepSize = session.AdvertisementInfo.StepSize
		}
		if session.SelectedPricing != nil {
			status.PricePerStep = session.SelectedPricing.PricePerStep
			status.PriceUnit = session.SelectedPricing.PriceUnit
			status.MintURL = session.SelectedPricing.MintURL
		}
		session.paymentMu.Unlock()

		session.trackerMu.Lock()
		if session.UsageTracker != nil {
			status.Usage = session.UsageTracker.GetCurrentUsage()
		}
		session.trackerMu.Unlock()
		if status.TotalAllotment >= status.Usage {
			status.Remaining = status.TotalAllotment - status.Usage
		}

		bootstrap := session.BootstrapStatus()
		status.BootstrapActive = bootstrap.Active
		status.BootstrapPhase = string(bootstrap.Phase)
		result = append(result, status)
	}
	return result
}

func peeringSessionStatus(status SessionStatus) string {
	switch status {
	case SessionActive:
		return "active"
	case SessionPaused:
		return "paused"
	case SessionExpired:
		return "expired"
	case SessionError:
		return "error"
	default:
		return "unknown"
	}
}
