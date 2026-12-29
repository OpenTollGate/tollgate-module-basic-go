package main

import (
	"context"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/wireless_gateway_manager"
)

const vendorIEEmitInterval = 5 * time.Minute

func clampUint16(v uint64) uint16 {
	if v > 65535 {
		return 65535
	}
	return uint16(v)
}

// vendorIEAdvertisementForConfig builds the unsigned discovery hint from the
// current config. Signed kind-10021 advertisements remain authoritative.
func vendorIEAdvertisementForConfig(cfg *config_manager.Config) (wireless_gateway_manager.TollGateAdvertisement, bool) {
	if cfg == nil || !cfg.UpstreamWifi.VendorIEDiscovery {
		return wireless_gateway_manager.TollGateAdvertisement{}, false
	}
	adv := wireless_gateway_manager.TollGateAdvertisement{
		Version:     1,
		IsReseller:  cfg.ResellerMode,
		HasInternet: true,
		OpenNetwork: true,
	}
	if len(cfg.AcceptedMints) > 0 {
		adv.MintURL = cfg.AcceptedMints[0].URL
		adv.PricePerStep = clampUint16(cfg.AcceptedMints[0].PricePerStep)
	}
	adv.StepSize = clampUint16(cfg.StepSize)
	if cfg.MaintainerNpub != "" {
		adv.Pubkey = []byte(cfg.MaintainerNpub)
	}
	return adv, true
}

// startVendorIEEmitter starts the periodic guest-only emitter only when the
// explicit vendor_ie_discovery opt-in is enabled. Disabled configs create no
// goroutine and perform no ubus writes.
func startVendorIEEmitter(cm *config_manager.ConfigManager, connector *wireless_gateway_manager.Connector, interval time.Duration) {
	if cm == nil || connector == nil {
		return
	}
	cfg := cm.GetConfig()
	if cfg == nil || !cfg.UpstreamWifi.VendorIEDiscovery {
		return
	}
	processor := wireless_gateway_manager.NewVendorElementProcessor(connector, true)
	sched, err := wireless_gateway_manager.NewVendorIEEmitterScheduler(processor, interval, func() (wireless_gateway_manager.TollGateAdvertisement, bool) {
		return vendorIEAdvertisementForConfig(cm.GetConfig())
	})
	if err != nil {
		mainLogger.WithError(err).Error("Vendor-IE emitter not started")
		return
	}
	go sched.Run(context.Background())
	mainLogger.WithField("interval", interval).Info("Vendor-IE guest emitter started")
}
