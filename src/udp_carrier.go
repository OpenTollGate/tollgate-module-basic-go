package main

import (
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/udpbond"
)

var udpCarrierCancel context.CancelFunc

// startUDPCarrier starts the opt-in experimental UDP-over-bond carrier when
// udp_carrier_enabled=true. It is non-fatal: a bad/missing endpoint or bind
// failure is returned for logging and the rest of TollGate keeps serving.
func startUDPCarrier(cfg *config_manager.Config) error {
	if cfg == nil || !cfg.UDPCarrierEnabled {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.UDPCarrierMode))
	if mode == "" {
		mode = "client"
	}
	ctx, cancel := context.WithCancel(context.Background())
	switch mode {
	case "server":
		if cfg.UDPCarrierListen == "" || cfg.UDPCarrierTarget == "" {
			cancel()
			return fmt.Errorf("udp carrier server needs udp_carrier_listen and udp_carrier_target")
		}
		target, err := net.ResolveUDPAddr("udp", cfg.UDPCarrierTarget)
		if err != nil {
			cancel()
			return fmt.Errorf("resolve udp_carrier_target: %w", err)
		}
		ln, err := net.Listen("tcp", cfg.UDPCarrierListen)
		if err != nil {
			cancel()
			return fmt.Errorf("listen udp carrier: %w", err)
		}
		srv := &udpbond.Server{Target: target}
		if udpCarrierCancel != nil {
			udpCarrierCancel()
		}
		udpCarrierCancel = cancel
		go func() {
			if err := srv.Serve(ctx, ln); err != nil {
				mainLogger.WithError(err).Warn("UDP carrier server stopped")
			}
		}()
		mainLogger.WithFields(map[string]interface{}{"listen": ln.Addr().String(), "target": target.String()}).Info("Experimental UDP-over-bond carrier server started")
		return nil
	case "client":
		if cfg.UDPCarrierListen == "" || cfg.UDPCarrierServer == "" {
			cancel()
			return fmt.Errorf("udp carrier client needs udp_carrier_listen and udp_carrier_server")
		}
		client := &udpbond.Client{ServerAddr: cfg.UDPCarrierServer, LocalUDPAddr: cfg.UDPCarrierListen}
		if udpCarrierCancel != nil {
			udpCarrierCancel()
		}
		udpCarrierCancel = cancel
		go func() {
			if err := client.Run(ctx, func(local string) {
				mainLogger.WithFields(map[string]interface{}{"local_udp": local, "carrier": cfg.UDPCarrierServer}).Info("Experimental UDP-over-bond carrier client ready")
			}); err != nil {
				mainLogger.WithError(err).Warn("UDP carrier client stopped")
			}
		}()
		return nil
	default:
		cancel()
		return fmt.Errorf("unknown udp_carrier_mode %q (client|server)", cfg.UDPCarrierMode)
	}
}

func stopUDPCarrier() {
	if udpCarrierCancel != nil {
		udpCarrierCancel()
		udpCarrierCancel = nil
	}
}
