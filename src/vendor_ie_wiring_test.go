package main

import (
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/wireless_gateway_manager"
)

type advertMerchant struct {
	*namedMerchant
	ad string
}

func (m *advertMerchant) GetAdvertisement() string { return m.ad }

func TestEmitGuestVendorIEForParsesAdvertisementAndHonoursGate(t *testing.T) {
	old := vendorIEAdvertiser
	defer func() { vendorIEAdvertiser = old }()
	var got []wireless_gateway_manager.TollGateAdvertisement
	vendorIEAdvertiser = func(adv wireless_gateway_manager.TollGateAdvertisement) error {
		got = append(got, adv)
		return nil
	}
	provider := &merchantTypesProvider{inner: merchant.NewMutexMerchantProvider(&advertMerchant{
		ad: `{"kind":10021,"pubkey":"aabb","tags":[["step_size","60000"],["price_per_step","cashu","3","sat","https://mint.example","1"]]}`,
	})}
	cfg := config_manager.NewDefaultConfig()
	cfg.UpstreamWifi.VendorIEDiscovery = true
	if err := emitGuestVendorIEFor(provider, cfg); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PricePerStep != 3 || got[0].StepSize != 60000 || got[0].MintURL != "https://mint.example" {
		t.Fatalf("advert = %+v", got)
	}
	// Disabled discovery is inert.
	cfg.UpstreamWifi.VendorIEDiscovery = false
	if err := emitGuestVendorIEFor(provider, cfg); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("disabled discovery emitted: %+v", got)
	}
	provider.inner.SetMerchant(&advertMerchant{})
	cfg.UpstreamWifi.VendorIEDiscovery = true
	if err := emitGuestVendorIEFor(provider, cfg); err == nil {
		t.Fatal("empty advertisement must report an error so the caller can log it without failing boot")
	}
}
