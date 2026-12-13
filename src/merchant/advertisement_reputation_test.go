package merchant

import (
	"encoding/json"
	"testing"

	"github.com/nbd-wtf/go-nostr"
)

func TestCreateAdvertisement_AdvertisesReputationTokens(t *testing.T) {
	old := ReputationTokens
	ReputationTokens = func() (uint64, string, bool) {
		return 700, "a21253e86f36426b72000bcb331caccf8a2a7424b2d51415e9af25961115dbf9", true
	}
	t.Cleanup(func() { ReputationTokens = old })

	cm, _ := setupTestConfigManager(t)
	tracker := newTestTracker(cm.GetConfig(), nil)
	ad, err := CreateAdvertisement(cm, tracker)
	if err != nil {
		t.Fatalf("CreateAdvertisement: %v", err)
	}
	var ev nostr.Event
	if err := json.Unmarshal([]byte(ad), &ev); err != nil {
		t.Fatalf("advertisement is not JSON: %v", err)
	}
	var tips, tokens bool
	for _, tag := range ev.Tags {
		switch tag[0] {
		case "tips":
			for _, word := range tag[1:] {
				if word == "11" {
					tips = true
				}
			}
		case "tokens":
			tokens = len(tag) == 3 && tag[1] == "700" && tag[2] == "a21253e86f36426b72000bcb331caccf8a2a7424b2d51415e9af25961115dbf9"
		}
	}
	if !tips {
		t.Errorf("advert does not list TIP 11 in tips: %v", ev.Tags)
	}
	if !tokens {
		t.Errorf("advert does not carry the tokens tag: %v", ev.Tags)
	}
}

func TestCreateAdvertisement_WithoutReputationTokens(t *testing.T) {
	old := ReputationTokens
	ReputationTokens = nil
	t.Cleanup(func() { ReputationTokens = old })

	cm, _ := setupTestConfigManager(t)
	tracker := newTestTracker(cm.GetConfig(), nil)
	ad, err := CreateAdvertisement(cm, tracker)
	if err != nil {
		t.Fatalf("CreateAdvertisement: %v", err)
	}
	var ev nostr.Event
	if err := json.Unmarshal([]byte(ad), &ev); err != nil {
		t.Fatalf("advertisement is not JSON: %v", err)
	}
	for _, tag := range ev.Tags {
		if tag[0] == "tokens" {
			t.Errorf("advert carries a tokens tag while the seller is off: %v", tag)
		}
	}
}
