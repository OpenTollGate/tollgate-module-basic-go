package merchant

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/nbd-wtf/go-nostr"
)

// updateGolden regenerates the golden advertisement fixtures. Run it after an
// intentional change to the advertisement shape, and read the diff — the diff
// IS the interop contract, so it should never be accepted unread.
var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/golden-advertisement-*.json")

// The advertisement is the only artifact an ESP32 and a Go gateway share, and
// until now no test pinned its exact bytes. Both sides build the same kind-10021
// event from different codebases, so a shape change on one side is invisible
// to the other side's tests and to every consumer that parses it.
//
// These tests pin the whole serialized event (not just the unit field) into
// testdata/, so any change to tag names, tag order, field counts or tag values
// fails here with a readable diff rather than at a customer's payment.
//
// The ESP32 counterpart this is compared against is main/tollgate_api.c
// (api_get_discovery), which emits, per reachable mint:
//
//	["price_per_step", "cashu", "<price>", "<wallet_unit>", "<mint_url>", "1"]
//
// A golden file here plus a fixture in physical-router-test-automation's ehash
// lane is what makes the two sides' shapes comparable without hardware on
// either end.
func TestGoldenAdvertisement_SatMint(t *testing.T) {
	srv := reachableServer(t)
	cm, cfg := goldenConfigManager(t, config_manager.MintConfig{
		URL: srv.URL, PricePerStep: 21, PriceUnit: "sat", MinPurchaseSteps: 1,
	})

	tracker := newTestTracker(cfg, nil)
	tracker.RunInitialProbe()

	ad, err := CreateAdvertisement(cm, tracker)
	if err != nil {
		t.Fatalf("CreateAdvertisement: %v", err)
	}
	assertGoldenAdvertisement(t, "golden-advertisement-sat.json", ad,
		map[string]string{srv.URL: "$MINT_URL"})
}

// The hashpool case: the mint issues an opaque per-epoch unit while the price is
// still denominated in sats. This is the shape whose absence broke interop —
// the tag carried "sat" while every token a miner held carried the epoch unit.
func TestGoldenAdvertisement_HashpoolEpochMint(t *testing.T) {
	srv := reachableServer(t)
	// price_unit must equal the mint's own unit: LoadConfig refuses to start a
	// router that publishes one unit and accepts another, so this is the only
	// hashpool config the module will actually serve.
	cm, cfg := goldenConfigManager(t, config_manager.MintConfig{
		URL: srv.URL, PricePerStep: 21, PriceUnit: hashpoolEpochUnit, Unit: hashpoolEpochUnit,
		MinPurchaseSteps: 1,
	})

	tracker := newTestTracker(cfg, nil)
	tracker.RunInitialProbe()

	ad, err := CreateAdvertisement(cm, tracker)
	if err != nil {
		t.Fatalf("CreateAdvertisement: %v", err)
	}
	assertGoldenAdvertisement(t, "golden-advertisement-hashpool.json", ad,
		map[string]string{srv.URL: "$MINT_URL"})

	// Belt and braces on the one field this fixture exists for: a golden file
	// that silently recorded "sat" would still match a regression.
	tags := advertisedTags(t, ad)
	if len(tags) != 1 || len(tags[0]) < 4 {
		t.Fatalf("expected one well-formed price tag, got %v", tags)
	}
	if tags[0][3] != hashpoolEpochUnit {
		t.Errorf("golden hashpool advertisement records unit %q, want %q",
			tags[0][3], hashpoolEpochUnit)
	}
}

// goldenConfigManager writes a config with a fixed metric and step size, then
// loads it. GetConfig() returns a deep copy whose scalar fields are the
// manager's, so assigning cfg.Metric on that copy changes nothing that
// CreateAdvertisement ever reads — the fixture would silently record the
// factory default (bytes / 22020096) instead of the values named here.
func goldenConfigManager(t *testing.T, mints ...config_manager.MintConfig) (*config_manager.ConfigManager, *config_manager.Config) {
	t.Helper()
	testDir := t.TempDir()
	t.Setenv("TOLLGATE_TEST_CONFIG_DIR", testDir)

	configPath := filepath.Join(testDir, "config.json")
	cm, err := config_manager.NewConfigManager(
		configPath,
		filepath.Join(testDir, "install.json"),
		filepath.Join(testDir, "identities.json"),
	)
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}

	onDisk := cm.GetConfig()
	onDisk.Metric = "milliseconds"
	onDisk.StepSize = 60000
	onDisk.AcceptedMints = mints
	if err := config_manager.SaveConfig(configPath, onDisk); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if err := cm.ReloadConfig(); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}

	cfg := cm.GetConfig()
	if cfg.Metric != "milliseconds" || cfg.StepSize != 60000 {
		t.Fatalf("fixture setup did not take: metric=%q step_size=%d", cfg.Metric, cfg.StepSize)
	}
	return cm, cfg
}

// assertGoldenAdvertisement compares the serialized event against
// testdata/<name>, with the local test-server URL substituted so the fixture is
// machine-independent. Signature and identity are stripped: they are random per
// run and are covered by their own tests, not by a wire-shape fixture.
func assertGoldenAdvertisement(t *testing.T, name, ad string, substitutions map[string]string) {
	t.Helper()

	var event nostr.Event
	if err := json.Unmarshal([]byte(ad), &event); err != nil {
		t.Fatalf("advertisement is not valid JSON: %v", err)
	}
	event.PubKey = "$PUBKEY"
	event.Sig = "$SIG"
	event.ID = "$ID"
	event.CreatedAt = 0

	for from, to := range substitutions {
		if from == "" {
			continue
		}
		for i, tag := range event.Tags {
			for j, field := range tag {
				if field == from {
					event.Tags[i][j] = to
				}
			}
		}
	}

	got, err := json.MarshalIndent(event, "", "  ")
	if err != nil {
		t.Fatalf("marshal golden: %v", err)
	}
	got = append(got, '\n')

	path := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatalf("mkdir testdata: %v", err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		t.Logf("rewrote %s", path)
		return
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (regenerate with -update-golden)", path, err)
	}
	if string(got) != string(want) {
		t.Errorf("advertisement wire shape changed.\n--- got ---\n%s\n--- want ---\n%s\n\n"+
			"If this change is intended, re-run with -update-golden and read the diff: "+
			"an ESP32 and the Go gateway both parse this event, so a shape change is "+
			"an interop change, not a formatting change.", got, want)
	}
}
