package merchant

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/nbd-wtf/go-nostr"
)

// buildAdvertisementForTest builds a signed advertisement from a config with one
// reachable mint, the same way TestCreateAdvertisement_SpeaksTheProtocolUnit does.
func buildAdvertisementForTest(t *testing.T) (nostr.Event, error) {
	t.Helper()
	srv := reachableServer(t)
	cm, _ := setupTestConfigManager(t)
	cfg := cm.GetConfig()
	cfg.AcceptedMints = []config_manager.MintConfig{
		{URL: srv.URL, PricePerStep: 10, PriceUnit: "sat", MinPurchaseSteps: 1},
	}
	tracker := newTestTracker(cfg, nil)
	tracker.RunInitialProbe()
	raw, err := CreateAdvertisement(cm, tracker)
	if err != nil {
		return nostr.Event{}, err
	}
	var ev nostr.Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// An advertisement with created_at = 0 is not a cosmetic defect.
//
// kind 10021 is addressable: a client keeps the NEWEST event per author, and a
// relay accepts whatever arrives because the signature over created_at=0 is
// perfectly valid. So an advert from 1970 is accepted, stored, and then ignored by
// every reader that already has any earlier advert from the same key -- including
// the one this gate published an hour ago. The gate believes it is advertising and
// nothing lists it.
//
// The relay in the cloud-lab lane takes it too (it checks the signature, not the
// clock), which is exactly why this needs a unit test rather than an integration
// one: the defect is invisible to anything that only asks "did a relay accept it".
func TestAdvertisementCarriesARealTimestamp(t *testing.T) {
	before := time.Now().Unix()
	event, err := buildAdvertisementForTest(t)
	if err != nil {
		t.Fatalf("build advertisement: %v", err)
	}
	after := time.Now().Unix()

	if event.CreatedAt == 0 {
		t.Fatal("created_at is 0 (1970); an addressable event with a 1970 timestamp " +
			"loses to every other advert the same key ever wrote, so the gate would " +
			"advertise into the void")
	}
	got := int64(event.CreatedAt)
	if got < before || got > after {
		t.Fatalf("created_at = %d, want a value in [%d, %d]: a timestamp outside the "+
			"build window is a stale or invented clock", got, before, after)
	}
}

// A republish must move the timestamp forward, or two adverts from one gate are
// indistinguishable to a client choosing the newest.
func TestRepublishedAdvertisementMovesCreatedAtForward(t *testing.T) {
	first, err := buildAdvertisementForTest(t)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	time.Sleep(1100 * time.Millisecond) // created_at has one-second resolution
	second, err := buildAdvertisementForTest(t)
	if err != nil {
		t.Fatalf("second build: %v", err)
	}
	if int64(second.CreatedAt) <= int64(first.CreatedAt) {
		t.Fatalf("republished created_at = %d does not move past the first %d; a client "+
			"cannot tell which advert is newer", second.CreatedAt, first.CreatedAt)
	}
}
