package main

import (
	"fmt"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
)

func enabledCfg() *config_manager.Config {
	return &config_manager.Config{
		SaleGateEnforce:    true,
		SaleGateRelays:     "wss://relay.one,wss://relay.two",
		UplinkEvidencePath: "/tmp/evidence.json",
		PaidBridge:         "br-lan",
	}
}

func advertFn() func() string { return func() string { return "" } }

// Enforcement off is the normal case for a router carrying this code with no evidence
// producer, and it must install nothing at all.
func TestSaleGateIsNotInstalledWhenEnforcementIsOff(t *testing.T) {
	merchant.UninstallSaleGate()
	t.Cleanup(merchant.UninstallSaleGate)

	cfg := enabledCfg()
	cfg.SaleGateEnforce = false
	installed, err := startSaleGate(cfg, advertFn(), "sk")
	if err != nil {
		t.Fatalf("off must not be an error: %v", err)
	}
	if installed {
		t.Fatal("a gate was installed with enforcement off")
	}
	// And the merchant must still behave as before: no gate means no gating.
	if allowed, _ := merchant.SaleAllowedForTest(); !allowed {
		t.Fatal("turning enforcement off left purchases gated")
	}
}

func TestNilConfigInstallsNothing(t *testing.T) {
	merchant.UninstallSaleGate()
	t.Cleanup(merchant.UninstallSaleGate)
	installed, err := startSaleGate(nil, advertFn(), "sk")
	if err != nil || installed {
		t.Fatalf("nil config: installed=%v err=%v", installed, err)
	}
}

// Missing configuration is fatal rather than defaulted: a seller that cannot be found
// or cannot measure is not selling, and a silent default would hide that.
func TestSaleGateRefusesIncompleteConfiguration(t *testing.T) {
	cases := map[string]func(*config_manager.Config, *string){
		"no relays":      func(c *config_manager.Config, _ *string) { c.SaleGateRelays = "" },
		"blank relays":   func(c *config_manager.Config, _ *string) { c.SaleGateRelays = " , , " },
		"no signing key": func(_ *config_manager.Config, key *string) { *key = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			merchant.UninstallSaleGate()
			t.Cleanup(merchant.UninstallSaleGate)
			cfg := enabledCfg()
			key := "sk"
			mutate(cfg, &key)
			if _, err := startSaleGate(cfg, advertFn(), key); err == nil {
				t.Fatal("incomplete configuration was accepted")
			}
			// Nothing half-installed: the merchant must not be gated by a broken setup.
			// A failed start must leave nothing installed, so the merchant keeps
			// selling exactly as it did before the feature was configured.
			if allowed, reason := merchant.SaleAllowedForTest(); !allowed {
				t.Fatalf("a failed start left the merchant gated: %q", reason)
			}
		})
	}
}

func TestSaleGateRefusesMissingAdvertisement(t *testing.T) {
	merchant.UninstallSaleGate()
	t.Cleanup(merchant.UninstallSaleGate)
	if _, err := startSaleGate(enabledCfg(), nil, "sk"); err == nil {
		t.Fatal("accepted enforcement with no advertisement source")
	}
}

// A complete configuration installs a gate, and from then on the merchant's answer
// comes from the evidence file. With no file, that answer is a refusal.
func TestInstalledGateRefusesWithNoEvidence(t *testing.T) {
	merchant.UninstallSaleGate()
	t.Cleanup(merchant.UninstallSaleGate)

	cfg := enabledCfg()
	cfg.UplinkEvidencePath = t.TempDir() + "/absent.json"
	installed, err := startSaleGate(cfg, advertFn(), "sk")
	if err != nil {
		t.Fatalf("startSaleGate: %v", err)
	}
	if !installed {
		t.Fatal("a complete configuration did not install a gate")
	}
	allowed, reason := merchant.SaleAllowedForTest()
	if allowed {
		t.Fatal("sold with no evidence file")
	}
	if reason == "" {
		t.Fatal("a refusal carried no reason a customer could read")
	}
}

// Turning enforcement off after installing is not a supported transition, and the
// second install must fail loudly rather than replace a gate that may have closed
// sales.
func TestSecondInstallIsRefused(t *testing.T) {
	merchant.UninstallSaleGate()
	t.Cleanup(merchant.UninstallSaleGate)

	cfg := enabledCfg()
	cfg.UplinkEvidencePath = t.TempDir() + "/absent.json"
	if _, err := startSaleGate(cfg, advertFn(), "sk"); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if _, err := startSaleGate(cfg, advertFn(), "sk"); err == nil {
		t.Fatal("a second gate replaced the first")
	}
}

func TestSplitRelaysDropsEmpties(t *testing.T) {
	got := splitRelays(" wss://a ,, wss://b ,")
	if len(got) != 2 || got[0] != "wss://a" || got[1] != "wss://b" {
		t.Fatalf("splitRelays = %v", got)
	}
	if n := len(splitRelays("")); n != 0 {
		t.Fatalf("empty string produced %d relays", n)
	}
}

// The invariant the boot order exists for: with enforcement ON, a gate that cannot be
// built must abort the boot. A router that would sell without being able to measure its
// own customer path must not reach the serving state, and "the flag is on but the gate
// is missing" must never be a state customers can reach.
func TestBootFailsWhenEnforcementIsOnAndTheGateCannotBeBuilt(t *testing.T) {
	merchant.UninstallSaleGate()
	t.Cleanup(merchant.UninstallSaleGate)

	cfg := enabledCfg()
	cfg.SaleGateRelays = "" // the gate cannot advertise, so it cannot be built
	if _, err := startSaleGate(cfg, advertFn(), "sk"); err == nil {
		t.Fatal("boot continued with enforcement on and no buildable gate")
	}

	// And nothing was left installed, so the merchant is not gated by a half-built
	// chain. This is the honest half-state: enforcement never started.
	if allowed, reason := merchant.SaleAllowedForTest(); !allowed {
		t.Fatalf("a failed boot left the merchant gated: %q", reason)
	}
}

// installSaleGateFromConfig is the function the boot sequence calls, and its error is
// what aborts the boot. Testing startSaleGate alone leaves the swallowing branch — the
// one that turns a fatal misconfiguration into a silent shop — unexercised. A mutation
// replacing `return err` with `return nil` there passed the whole suite until this test
// existed.
func TestInstallSaleGateFromConfigPropagatesTheFailure(t *testing.T) {
	merchant.UninstallSaleGate()
	t.Cleanup(merchant.UninstallSaleGate)

	prev := configManager
	t.Cleanup(func() { configManager = prev })

	cfg := enabledCfg()
	cfg.SaleGateRelays = "" // unbuildable
	stageConfig(t, cfg)

	m := &stubMerchant{advert: func() string { return "" }}
	err := installSaleGateFromConfig(m)
	if err == nil {
		t.Fatal("installSaleGateFromConfig swallowed a fatal misconfiguration")
	}

	// And a nil merchant is a failure too, not a no-op.
	if err := installSaleGateFromConfig(nil); err == nil {
		t.Fatal("a nil merchant was accepted")
	}
}

// Enforcement off must be a true no-op through the boot entry point as well.
func TestInstallSaleGateFromConfigNoOpWhenOff(t *testing.T) {
	merchant.UninstallSaleGate()
	t.Cleanup(merchant.UninstallSaleGate)
	prev := configManager
	t.Cleanup(func() { configManager = prev })

	cfg := enabledCfg()
	cfg.SaleGateEnforce = false
	cfg.SaleGateRelays = ""
	stageConfig(t, cfg)
	if err := installSaleGateFromConfig(&stubMerchant{advert: func() string { return "" }}); err != nil {
		t.Fatalf("enforcement off returned an error: %v", err)
	}
	if allowed, reason := merchant.SaleAllowedForTest(); !allowed {
		t.Fatalf("enforcement off left the merchant gated: %q", reason)
	}
}

// stageConfig builds a ConfigManager over a temp dir, publishes it to the package
// variable the boot path reads, and writes cfg into the manager's own view so
// GetConfig returns what this test staged.
func stageConfig(t *testing.T, cfg *config_manager.Config) {
	t.Helper()
	dir := t.TempDir()
	cm, err := config_manager.NewConfigManager(
		dir+"/config.json", dir+"/install.json", dir+"/identities.json")
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}
	// Store the staged config through the manager so GetConfig and the file agree.
	if err := config_manager.SetDotPath(cm, "sale_gate_enforce", fmt.Sprintf("%t", cfg.SaleGateEnforce)); err != nil {
		t.Fatalf("stage sale_gate_enforce: %v", err)
	}
	if err := config_manager.SetDotPath(cm, "sale_gate_relays", cfg.SaleGateRelays); err != nil {
		t.Fatalf("stage sale_gate_relays: %v", err)
	}
	if err := config_manager.SetDotPath(cm, "uplink_evidence_path", cfg.UplinkEvidencePath); err != nil {
		t.Fatalf("stage uplink_evidence_path: %v", err)
	}
	if cfg.PaidBridge != "" {
		if err := config_manager.SetDotPath(cm, "paid_bridge", cfg.PaidBridge); err != nil {
			t.Fatalf("stage paid_bridge: %v", err)
		}
	}
	configManager = cm
}

// stubMerchant is the minimum boot path needs: an advertisement and nothing else.
type stubMerchant struct {
	merchant.MerchantInterface
	advert func() string
}

func (s *stubMerchant) GetAdvertisement() string { return s.advert() }
