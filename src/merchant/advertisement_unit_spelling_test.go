package merchant

import (
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// The advertised unit must be canonical, whoever supplied it.
//
// Config validation compares the mint's `unit` against `price_unit` after
// lowercasing and trimming both (config_manager/unit_pricing_validate.go), so a
// config carrying `"unit": "MB"` is accepted as consistent with
// `"price_unit": "MB"`. But the advertisement is read by a client that compares
// the tag against the unit string inside a token, and Cashu units are lowercase
// on the wire. Publishing "MB" there reproduces the "sats" vs "sat" defect the
// canonicalisation exists to prevent: the tag looks right to a human and never
// matches a real token.
//
// This test exists because taking `mintConfig.Unit` verbatim — which is what
// makes the unit reachable at all — also took its spelling verbatim.
func TestCreateAdvertisement_CanonicalisesTheMintsOwnUnit(t *testing.T) {
	srv := reachableServer(t)

	for _, spelling := range []string{"MB", "mb", " Mb ", "MB "} {
		t.Run(spelling, func(t *testing.T) {
			cm, _ := setupTestConfigManager(t)
			cfg := cm.GetConfig()
			cfg.AcceptedMints = []config_manager.MintConfig{
				{URL: srv.URL, PricePerStep: 21, PriceUnit: spelling, Unit: spelling, MinPurchaseSteps: 1},
			}

			tracker := newTestTracker(cfg, nil)
			tracker.RunInitialProbe()

			ad, err := CreateAdvertisement(cm, tracker)
			if err != nil {
				t.Fatalf("CreateAdvertisement: %v", err)
			}
			tags := advertisedTags(t, ad)
			if len(tags) != 1 || len(tags[0]) < 4 {
				t.Fatalf("expected one well-formed price tag, got %v", tags)
			}
			if got := tags[0][3]; got != "mb" {
				t.Errorf("configured unit %q advertised as %q, want %q.\n"+
					"Cashu units are lowercase on the wire; a client compares this "+
					"string against the unit inside a token, so a non-canonical "+
					"spelling never matches (tag: %v)", spelling, got, "mb", tags[0])
			}
			if strings.ToLower(tags[0][3]) != tags[0][3] {
				t.Errorf("advertised unit %q is not lowercase", tags[0][3])
			}
		})
	}
}
