package main

import (
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func TestVendorIEAdvertisementForConfigDisabledByDefault(t *testing.T) {
	cfg := config_manager.NewDefaultConfig()
	if _, ok := vendorIEAdvertisementForConfig(cfg); ok {
		t.Fatal("default config must not produce a vendor-IE advertisement")
	}
	var nilCfg *config_manager.Config
	if _, ok := vendorIEAdvertisementForConfig(nilCfg); ok {
		t.Fatal("nil config must not produce an advertisement")
	}
}

func TestVendorIEAdvertisementForConfigMapsCoarseHint(t *testing.T) {
	cfg := config_manager.NewDefaultConfig()
	cfg.UpstreamWifi.VendorIEDiscovery = true
	cfg.ResellerMode = true
	cfg.StepSize = 70000
	cfg.MaintainerNpub = "npub1fixture"
	cfg.AcceptedMints = []config_manager.MintConfig{{URL: "https://mint.example", PricePerStep: 7}}
	adv, ok := vendorIEAdvertisementForConfig(cfg)
	if !ok {
		t.Fatal("enabled config did not produce advertisement")
	}
	if adv.Version != 1 || !adv.IsReseller || !adv.HasInternet || !adv.OpenNetwork {
		t.Fatalf("advertisement flags wrong: %#v", adv)
	}
	if adv.MintURL != "https://mint.example" || adv.PricePerStep != 7 || adv.StepSize != 65535 {
		t.Fatalf("advertisement pricing/mint wrong: %#v", adv)
	}
	if string(adv.Pubkey) != "npub1fixture" {
		t.Fatalf("advertisement pubkey hint wrong: %q", adv.Pubkey)
	}
}
