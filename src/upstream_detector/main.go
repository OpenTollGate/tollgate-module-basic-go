package upstream_detector

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/upstream_session_manager"
	"github.com/sirupsen/logrus"
)

// upstreamDetector implements the UpstreamDetector interface
type upstreamDetector struct {
	config                 *config_manager.UpstreamDetectorConfig
	configManager          *config_manager.ConfigManager
	networkMonitor         NetworkMonitor
	upstreamSessionManager upstream_session_manager.UpstreamSessionManagerInterface
	// bondSink is optional: nil on a node that has not opted into an MPTCP
	// bond. Every call site guards for nil so behaviour is unchanged when it
	// is absent.
	bondSink InterfaceEventSink

	// Control channels
	stopChan chan struct{}
	wg       sync.WaitGroup
	running  bool
	mu       sync.RWMutex
}

// NewUpstreamDetector creates a new upstream detector instance
func NewUpstreamDetector(configManager *config_manager.ConfigManager) (UpstreamDetector, error) {
	if configManager == nil {
		return nil, fmt.Errorf("config manager is required")
	}

	// Load configuration from config manager
	mainConfig := configManager.GetConfig()
	if mainConfig == nil {
		return nil, fmt.Errorf("failed to get main configuration")
	}

	config := &mainConfig.UpstreamDetector

	// Create network monitor
	networkMonitor := NewNetworkMonitor(config)

	ud := &upstreamDetector{
		config:         config,
		configManager:  configManager,
		networkMonitor: networkMonitor,
		stopChan:       make(chan struct{}),
	}

	return ud, nil
}

// Start begins monitoring network changes
func (ud *upstreamDetector) Start() error {
	ud.mu.Lock()
	defer ud.mu.Unlock()

	if ud.running {
		return fmt.Errorf("upstream detector is already running")
	}

	logger.Info("Starting UpstreamDetector network monitoring")

	// Start network monitor
	err := ud.networkMonitor.Start()
	if err != nil {
		return fmt.Errorf("failed to start network monitor: %w", err)
	}

	ud.running = true
	ud.wg.Add(2) // Event loop + periodic check
	go ud.eventLoop()
	go ud.periodicGatewayCheck()

	// Perform initial interface scan to report existing gateways
	go ud.performInitialInterfaceScan()

	logger.Info("UpstreamDetector started successfully")
	return nil
}

// Stop stops the upstream detector monitoring
func (ud *upstreamDetector) Stop() error {
	ud.mu.Lock()
	defer ud.mu.Unlock()

	if !ud.running {
		return nil
	}

	logger.Info("Stopping UpstreamDetector")

	// Stop network monitor
	err := ud.networkMonitor.Stop()
	if err != nil {
		logger.WithError(err).Error("Error stopping network monitor")
	}

	// Stop event loop
	close(ud.stopChan)
	ud.running = false
	ud.wg.Wait()

	logger.Info("UpstreamDetector stopped successfully")
	return nil
}

// SetUpstreamSessionManager sets the upstream session manager for upstream TollGate management
func (ud *upstreamDetector) SetUpstreamSessionManager(usm upstream_session_manager.UpstreamSessionManagerInterface) {
	ud.mu.Lock()
	defer ud.mu.Unlock()

	ud.upstreamSessionManager = usm
	logger.Info("UpstreamSessionManager set for UpstreamDetector")
}

// SetBondReconciler wires the MPTCP bond to this detector's interface events.
//
// Called by main.go when the node's config enables a bond. Passing nil (or
// never calling it) leaves behaviour exactly as before, so a node that never
// opted in is unaffected.
func (ud *upstreamDetector) SetBondReconciler(sink InterfaceEventSink) {
	ud.mu.Lock()
	defer ud.mu.Unlock()

	ud.bondSink = sink
	if sink == nil {
		logger.Info("MPTCP bond reconciler not set; bond disabled")
		return
	}
	logger.Info("MPTCP bond reconciler set for UpstreamDetector")
}

// eventLoop is the main event processing loop
func (ud *upstreamDetector) eventLoop() {
	defer ud.wg.Done()

	logger.Info("UpstreamDetector event loop started")

	for {
		select {
		case <-ud.stopChan:
			logger.Info("UpstreamDetector event loop stopping")
			return

		case event := <-ud.networkMonitor.Events():
			ud.handleNetworkEvent(event)
		}
	}
}

// handleNetworkEvent processes a network event
func (ud *upstreamDetector) handleNetworkEvent(event NetworkEvent) {
	logger.WithFields(logrus.Fields{
		"event_type": ud.eventTypeToString(event.Type),
		"interface":  event.InterfaceName,
	}).Debug("Processing network event")

	switch event.Type {
	case EventInterfaceUp:
		ud.handleInterfaceUp(event)
	case EventInterfaceDown:
		ud.handleInterfaceDown(event)
	case EventAddressAdded:
		ud.handleAddressAdded(event)
	case EventAddressDeleted:
		ud.handleAddressDeleted(event)
	default:
		logger.WithField("event_type", event.Type).Warn("Unhandled network event type")
	}
}

// handleInterfaceUp handles interface up events
func (ud *upstreamDetector) handleInterfaceUp(event NetworkEvent) {
	// The bond learns about the uplink regardless of whether a gateway was
	// resolved: an interface can be part of the bond before it has a default
	// route, and the reconciler decides what that means.
	if ud.bondSink != nil {
		if addr := eventUplinkAddress(event); addr == "" {
			logger.WithField("interface", event.InterfaceName).
				Debug("Interface is up without an IPv4 address; bond waits for the address event")
		} else if err := ud.bondSink.HandleInterfaceUp(event.InterfaceName, addr); err != nil {
			logger.WithError(err).WithField("interface", event.InterfaceName).
				Error("MPTCP bond failed to register uplink")
		}
	}

	if event.GatewayIP == "" {
		logger.WithField("interface", event.InterfaceName).Debug("Interface is up but no gateway found")
		return
	}

	logger.WithFields(logrus.Fields{
		"interface": event.InterfaceName,
		"gateway":   event.GatewayIP,
	}).Info("Interface is up with gateway - notifying upstream session manager")

	// Report gateway to upstream session manager
	ud.reportGatewayToUSM(event.InterfaceName, event.InterfaceInfo.MacAddress, event.GatewayIP)
}

// handleInterfaceDown handles interface down events
func (ud *upstreamDetector) handleInterfaceDown(event NetworkEvent) {
	logger.WithField("interface", event.InterfaceName).Info("Interface is down - notifying upstream session manager")

	// Withdraw the uplink from the bond: a departed interface's address must
	// not stay advertised, or the peer wastes JOIN attempts on a dead path.
	if ud.bondSink != nil {
		if err := ud.bondSink.HandleInterfaceDown(event.InterfaceName); err != nil {
			logger.WithError(err).WithField("interface", event.InterfaceName).
				Error("MPTCP bond failed to withdraw uplink")
		}
	}

	// Notify upstream session manager of disconnect
	if ud.upstreamSessionManager != nil {
		err := ud.upstreamSessionManager.HandleDisconnect(event.InterfaceName)
		if err != nil {
			logger.WithFields(logrus.Fields{
				"interface": event.InterfaceName,
				"error":     err,
			}).Error("Error notifying upstream session manager of disconnect")
		}
	} else {
		logger.WithField("interface", event.InterfaceName).Debug("No upstream session manager set - cannot notify of disconnect")
	}
}

// handleAddressAdded handles address added events
func (ud *upstreamDetector) handleAddressAdded(event NetworkEvent) {
	// A new address on an uplink is the common DHCP-renewal / STA-association
	// path, and it is exactly when the bond needs to (re)register an endpoint.
	if ud.bondSink != nil {
		if addr := eventUplinkAddress(event); addr == "" {
			logger.WithField("interface", event.InterfaceName).
				Warn("Address event without an IPv4 address; bond not updated")
		} else if err := ud.bondSink.HandleAddressAdded(event.InterfaceName, addr); err != nil {
			logger.WithError(err).WithField("interface", event.InterfaceName).
				Error("MPTCP bond failed to register uplink address")
		}
	}

	// For address changes, report the gateway to upstream session manager
	if event.GatewayIP != "" {
		logger.WithFields(logrus.Fields{
			"interface": event.InterfaceName,
			"gateway":   event.GatewayIP,
		}).Debug("Address added to interface with gateway - notifying upstream session manager")
		ud.reportGatewayToUSM(event.InterfaceName, event.InterfaceInfo.MacAddress, event.GatewayIP)
	}
}

// handleAddressDeleted handles address deleted events
func (ud *upstreamDetector) handleAddressDeleted(event NetworkEvent) {
	logger.WithField("interface", event.InterfaceName).Debug("Address deleted from interface - notifying upstream session manager of potential disconnection")

	// The bond must drop the endpoint for a vanished address.
	if ud.bondSink != nil {
		if err := ud.bondSink.HandleAddressDeleted(event.InterfaceName, event.Address); err != nil {
			logger.WithError(err).WithField("interface", event.InterfaceName).
				Error("MPTCP bond failed to withdraw uplink address")
		}
	}

	// Notify upstream session manager of potential disconnect
	if ud.upstreamSessionManager != nil {
		err := ud.upstreamSessionManager.HandleDisconnect(event.InterfaceName)
		if err != nil {
			logger.WithFields(logrus.Fields{
				"interface": event.InterfaceName,
				"error":     err,
			}).Error("Error notifying upstream session manager of disconnect")
		}
	}
}

// reportGatewayToUSM reports a discovered gateway to the upstream session manager
func (ud *upstreamDetector) reportGatewayToUSM(interfaceName, macAddress, gatewayIP string) {
	if ud.upstreamSessionManager == nil {
		logger.WithFields(logrus.Fields{
			"interface": interfaceName,
			"gateway":   gatewayIP,
		}).Warn("⚠️ No upstream session manager set - cannot report gateway")
		return
	}

	logger.WithFields(logrus.Fields{
		"interface": interfaceName,
		"gateway":   gatewayIP,
		"mac":       macAddress,
	}).Info("📡 Reporting gateway to upstream session manager")

	// Report gateway to upstream session manager - it will handle all TollGate logic
	err := ud.upstreamSessionManager.HandleGatewayConnected(interfaceName, macAddress, gatewayIP)
	if err != nil {
		logger.WithFields(logrus.Fields{
			"interface": interfaceName,
			"gateway":   gatewayIP,
			"error":     err,
		}).Debug("Upstream session manager reported error for gateway (will retry via polling)")
	} else {
		logger.WithFields(logrus.Fields{
			"interface": interfaceName,
			"gateway":   gatewayIP,
		}).Info("✅ Successfully reported gateway to upstream session manager")
	}
}

// eventTypeToString converts event type to string for logging
func (ud *upstreamDetector) eventTypeToString(eventType EventType) string {
	switch eventType {
	case EventInterfaceUp:
		return "InterfaceUp"
	case EventInterfaceDown:
		return "InterfaceDown"
	case EventRouteDeleted:
		return "RouteDeleted"
	case EventAddressAdded:
		return "AddressAdded"
	case EventAddressDeleted:
		return "AddressDeleted"
	default:
		return fmt.Sprintf("Unknown(%d)", eventType)
	}
}

// periodicGatewayCheck periodically checks for gateways on connected interfaces
func (ud *upstreamDetector) periodicGatewayCheck() {
	defer ud.wg.Done()

	// Check every 30 seconds for gateways that may have become available
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	logger.Info("Starting periodic gateway check (every 30s)")

	for {
		select {
		case <-ud.stopChan:
			logger.Info("Periodic gateway check stopping")
			return

		case <-ticker.C:
			ud.checkInterfacesForGateways()
		}
	}
}

// checkInterfacesForGateways checks all interfaces for gateways and reports them
func (ud *upstreamDetector) checkInterfacesForGateways() {
	logger.Debug("Periodic check: scanning interfaces for upstream gateways")
	ud.reportGatewaysForInterfaces()
}

// reportGatewaysForInterfaces reports the gateway of every interface that
// can carry an upstream to the upstream session manager, which handles
// deduplication via its known-gateway set.
func (ud *upstreamDetector) reportGatewaysForInterfaces() {
	interfaces, err := ud.networkMonitor.GetCurrentInterfaces()
	if err != nil {
		logger.WithError(err).Debug("Error getting current interfaces")
		return
	}

	for _, iface := range interfaces {
		if !iface.IsUpstreamGatewayCandidate() {
			continue
		}

		gatewayIP := ud.networkMonitor.GetGatewayForInterface(iface.Name)
		if gatewayIP == "" {
			continue
		}

		ud.reportGatewayToUSM(iface.Name, iface.MacAddress, gatewayIP)
	}
}

// performInitialInterfaceScan scans existing network interfaces on startup
func (ud *upstreamDetector) performInitialInterfaceScan() {
	// Small delay to allow the system to fully initialize
	time.Sleep(2 * time.Second)

	logger.Info("Performing initial interface scan to report existing gateways")
	// The netlink monitors only report CHANGES. An uplink that associated
	// before the daemon started would otherwise never reach the bond
	// reconciler, so seed it from the interfaces already up.
	if interfaces, err := ud.networkMonitor.GetCurrentInterfaces(); err != nil {
		logger.WithError(err).Debug("Initial bond uplink scan failed")
	} else {
		ud.seedBondUplinks(interfaces)
	}
	ud.reportGatewaysForInterfaces()

	logger.Info("Initial interface scan completed")
}

// seedBondUplinks feeds existing up interfaces to the bond reconciler.
//
// This is the startup counterpart to the netlink event handlers: without it
// the reconciler receives no address for an uplink that was already associated
// when tollgate-wrt started, so the bond stays unconfigured until the link
// flaps. The reconciler ignores interfaces that are not in the bond's uplink
// list.
func (ud *upstreamDetector) seedBondUplinks(interfaces []*InterfaceInfo) {
	if ud.bondSink == nil {
		return
	}
	for _, iface := range interfaces {
		if iface == nil || !iface.IsUp || iface.IsLoopback || iface.IsBridge {
			continue
		}
		addr := firstIPv4(iface.IPAddresses)
		if addr == "" {
			continue
		}
		if err := ud.bondSink.HandleInterfaceUp(iface.Name, addr); err != nil {
			logger.WithError(err).WithField("interface", iface.Name).
				Error("MPTCP bond failed to register existing uplink")
		}
	}
}

// eventUplinkAddress is the local address a bond endpoint should use.
//
// Address is authoritative; InterfaceInfo.IPAddresses is the fallback for an
// event built before Address was populated. GatewayIP is a different fact and
// must never be substituted: it produced endpoints for the router's next hop
// instead of the uplink's own address.
func eventUplinkAddress(event NetworkEvent) string {
	if addr := strings.TrimSpace(event.Address); addr != "" {
		return addr
	}
	if event.InterfaceInfo != nil {
		for _, raw := range event.InterfaceInfo.IPAddresses {
			ip := net.ParseIP(raw)
			if ip == nil {
				if parsed, _, err := net.ParseCIDR(raw); err == nil {
					ip = parsed
				}
			}
			if ip == nil {
				continue
			}
			if ip4 := ip.To4(); ip4 != nil {
				return ip4.String()
			}
		}
	}
	return ""
}
