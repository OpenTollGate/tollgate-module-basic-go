package main

import (
	"fmt"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/wireless_gateway_manager"
)

// vendorIEAdvertiser is the seam tests replace; production builds a processor
// on the shared connector and emits to guest hostapd interfaces only.
var vendorIEAdvertiser = func(adv wireless_gateway_manager.TollGateAdvertisement) error {
	p := wireless_gateway_manager.NewVendorElementProcessor(sharedConnector, true)
	return wireless_gateway_manager.EmitTollGateVendorIE(p, adv)
}

// emitGuestVendorIEFor wires the pre-association discovery hint into the
// daemon: on boot and after a config apply/restart it takes the signed
// kind-10021 advertisement's hint fields (price, step, mint, pubkey) and asks
// hostapd to beacon them in the TollGate vendor IE. Failure is deliberately
// non-fatal: the signed :2121 advertisement remains authoritative and the
// portal must still serve.
func emitGuestVendorIEFor(provider *merchantTypesProvider, cfg *config_manager.Config) error {
	if cfg == nil || !cfg.UpstreamWifi.VendorIEDiscovery {
		return nil
	}
	if provider == nil || provider.inner == nil {
		return fmt.Errorf("merchant provider unavailable")
	}
	m, ok := provider.inner.GetMerchant().(interface{ GetAdvertisement() string })
	if !ok {
		return fmt.Errorf("merchant does not expose an advertisement")
	}
	raw := m.GetAdvertisement()
	if raw == "" {
		return fmt.Errorf("merchant advertisement is empty (starting/degraded); vendor IE not applied")
	}
	adv, err := wireless_gateway_manager.AdvertisementFromSignedEvent([]byte(raw))
	if err != nil {
		return err
	}
	return vendorIEAdvertiser(adv)
}
