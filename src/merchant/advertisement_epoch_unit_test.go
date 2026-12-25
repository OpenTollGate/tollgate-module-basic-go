package merchant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/nbd-wtf/go-nostr"
)

// advertisedTags returns every price_per_step tag in an advertisement.
func advertisedTags(t *testing.T, ad string) []nostr.Tag {
	t.Helper()
	var event nostr.Event
	if err := json.Unmarshal([]byte(ad), &event); err != nil {
		t.Fatalf("advertisement is not valid JSON: %v", err)
	}
	var tags []nostr.Tag
	for _, candidate := range event.Tags {
		if len(candidate) > 0 && candidate[0] == "price_per_step" {
			tags = append(tags, candidate)
		}
	}
	return tags
}

// An operator who configures a hashpool mint must have that mint's unit
// advertised verbatim, not overwritten by the pricing unit.
//
// This is the ESP32 <-> gateway interop question in one assertion. The ESP32
// advertises whatever its wallet holds -- main/tollgate_api.c puts
// nucula_wallet_unit() straight into this tag -- so if the gateway rewrote the
// unit the two disagree and no purchase completes.
//
// The defect this pins: MintConfig carries both Unit ("what this mint issues")
// and PriceUnit ("what the price is denominated in"), and the advertisement read
// only PriceUnit. On a hashpool mint PriceUnit is "sat" while the mint issues
// "hash_<64hex>_<epoch>", so the tag claimed a satoshi mint and no token the
// customer actually held could match it.
func TestCreateAdvertisement_AdvertisesTheMintsOwnUnit(t *testing.T) {
	srv := reachableServer(t)

	cm, _ := setupTestConfigManager(t)
	cfg := cm.GetConfig()
	cfg.AcceptedMints = []config_manager.MintConfig{
		{URL: srv.URL, PricePerStep: 21, PriceUnit: "sat", Unit: hashpoolEpochUnit, MinPurchaseSteps: 1},
	}

	tracker := newTestTracker(cfg, nil)
	tracker.RunInitialProbe()

	ad, err := CreateAdvertisement(cm, tracker)
	if err != nil {
		t.Fatalf("CreateAdvertisement: %v", err)
	}
	tags := advertisedTags(t, ad)
	if len(tags) != 1 {
		t.Fatalf("expected one price_per_step tag, got %d: %v", len(tags), tags)
	}
	tag := tags[0]
	if len(tag) < 6 {
		t.Fatalf("price_per_step tag is malformed (want 6 fields): %v", tag)
	}

	if got := tag[3]; got != hashpoolEpochUnit {
		t.Errorf("advertised unit = %q, want the mint's own unit %q.\n"+
			"The ESP32 advertises its wallet's unit verbatim; a gateway that "+
			"advertises a different one can never match a hashpool token "+
			"(tag: %v)", got, hashpoolEpochUnit, tag)
	}

	// The epoch half must survive in full. A truncated unit still looks
	// plausible in a log and fails only at the customer's payment.
	if !strings.Contains(tag[3], "_1883276439067173") {
		t.Errorf("the epoch half of the unit was lost: %q", tag[3])
	}
	if tag[4] != srv.URL {
		t.Errorf("mint url = %q, want %q", tag[4], srv.URL)
	}
}

// A mint configured the old way -- Unit empty, priced in sats -- must keep
// advertising "sat". That is every existing config on every deployed router,
// and the fix above must not disturb it.
func TestCreateAdvertisement_EmptyMintUnitStillAdvertisesSat(t *testing.T) {
	srv := reachableServer(t)

	cm, _ := setupTestConfigManager(t)
	cfg := cm.GetConfig()
	cfg.AcceptedMints = []config_manager.MintConfig{
		{URL: srv.URL, PricePerStep: 10, PriceUnit: "sats", MinPurchaseSteps: 1},
	}

	tracker := newTestTracker(cfg, nil)
	tracker.RunInitialProbe()

	ad, err := CreateAdvertisement(cm, tracker)
	if err != nil {
		t.Fatalf("CreateAdvertisement: %v", err)
	}
	tags := advertisedTags(t, ad)
	if len(tags) != 1 {
		t.Fatalf("expected one price_per_step tag, got %d: %v", len(tags), tags)
	}
	if got := tags[0][3]; got != config_manager.CanonicalSatoshiUnit {
		t.Errorf("advertised unit = %q, want %q for a config with no explicit "+
			"mint unit (tag: %v)", got, config_manager.CanonicalSatoshiUnit, tags[0])
	}
}

// Two mints, two units, one advertisement. A gateway serving both a satoshi
// mint and a hashpool mint must advertise both units, because a customer may
// hold either.
//
// The failure this guards: keeping only the first tag, or deduplicating by
// anything that ignores the unit, silently drops one and halves the gateway's
// reach with no error anywhere.
func TestCreateAdvertisement_KeepsBothUnitsForTwoMints(t *testing.T) {
	satMint := reachableServer(t)
	epochMint := reachableServer(t)

	cm, _ := setupTestConfigManager(t)
	cfg := cm.GetConfig()
	cfg.AcceptedMints = []config_manager.MintConfig{
		{URL: satMint.URL, PricePerStep: 10, PriceUnit: "sat", MinPurchaseSteps: 1},
		{URL: epochMint.URL, PricePerStep: 21, PriceUnit: "sat", Unit: hashpoolEpochUnit, MinPurchaseSteps: 1},
	}

	tracker := newTestTracker(cfg, nil)
	tracker.RunInitialProbe()

	ad, err := CreateAdvertisement(cm, tracker)
	if err != nil {
		t.Fatalf("CreateAdvertisement: %v", err)
	}
	tags := advertisedTags(t, ad)
	if len(tags) != 2 {
		t.Fatalf("expected exactly two price tags, got %d: %v", len(tags), tags)
	}

	units := map[string]string{}
	for _, tag := range tags {
		if len(tag) >= 5 {
			units[tag[3]] = tag[4]
		}
	}

	if units[config_manager.CanonicalSatoshiUnit] != satMint.URL {
		t.Errorf("the satoshi mint's unit is missing or points elsewhere: %v", units)
	}
	if units[hashpoolEpochUnit] != epochMint.URL {
		t.Errorf("the epoch mint's unit is missing or points elsewhere: %v -- a "+
			"gateway serving both mints must offer both, or half its customers "+
			"cannot pay", units)
	}
}
