package main

import (
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/reserve"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// stageConfigWithFloors publishes a config whose accepted mints carry the floors the
// reporter should use.
func stageConfigWithFloors(t *testing.T, mints []config_manager.MintConfig) {
	t.Helper()
	stageConfig(t, &config_manager.Config{})
	cm := configManager
	// The manager owns the config; write the mint list through it so GetConfig agrees.
	for i, mint := range mints {
		prefix := "accepted_mints." + itoa(i) + "."
		if err := config_manager.SetDotPath(cm, prefix+"url", mint.URL); err != nil {
			t.Fatalf("stage mint %d url: %v", i, err)
		}
		if err := config_manager.SetDotPath(cm, prefix+"min_balance", itoa(int(mint.MinBalance))); err != nil {
			t.Fatalf("stage mint %d floor: %v", i, err)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

type balanceMerchant struct {
	stubMerchant
	balances map[string]uint64
}

func (b balanceMerchant) GetAllMintBalances() map[string]uint64 { return b.balances }

// The reporter uses the floor the config already names, and reports without refusing.
func TestInstallReserveReporterUsesConfiguredFloors(t *testing.T) {
	prev := configManager
	t.Cleanup(func() { configManager = prev })
	prevReporter := reserveReporter
	t.Cleanup(func() { reserveReporter = prevReporter })

	stageConfigWithFloors(t, []config_manager.MintConfig{
		{URL: "https://mint.a", MinBalance: 64},
	})

	m := &balanceMerchant{balances: map[string]uint64{"https://mint.a": 10}}
	installReserveReporter(m)
	if reserveReporter == nil {
		t.Fatal("no reporter installed")
	}
	alarms := reserveReporter.Report(nil)
	if len(alarms) != 1 {
		t.Fatalf("alarms = %d want 1", len(alarms))
	}
	if alarms[0].Mint != "https://mint.a" || alarms[0].Floor != 64 {
		t.Fatalf("alarm does not carry the configured floor: %+v", alarms[0])
	}
	if alarms[0].Level != reserve.LevelWarn {
		t.Fatalf("level = %q", alarms[0].Level)
	}
}

// A nil merchant installs nothing, and that is not an error: a diagnostic that can abort a
// boot has become an outage.
func TestInstallReserveReporterToleratesMissingMerchant(t *testing.T) {
	prevReporter := reserveReporter
	t.Cleanup(func() { reserveReporter = prevReporter })
	reserveReporter = nil
	installReserveReporter(nil)
	if reserveReporter != nil {
		t.Fatal("a reporter was installed for a nil merchant")
	}
}

// The zero-float state is reported, and nothing in the path refuses a sale.
func TestReserveReporterReportsZeroFloatWithoutRefusing(t *testing.T) {
	prev := configManager
	t.Cleanup(func() { configManager = prev })
	prevReporter := reserveReporter
	t.Cleanup(func() { reserveReporter = prevReporter })

	stageConfigWithFloors(t, []config_manager.MintConfig{
		{URL: "https://mint.a", MinBalance: 64},
	})

	m := &balanceMerchant{balances: map[string]uint64{"https://mint.a": 0}}
	installReserveReporter(m)
	if reserveReporter.Funded() {
		t.Fatal("a zero balance reported funded")
	}
	// Reporting does not touch the sale gate at all: the merchant's own answer is
	// unaffected by a reserve observation.
	alarms := reserveReporter.Report(nil)
	if len(alarms) != 1 || alarms[0].Level != reserve.LevelEmpty {
		t.Fatalf("zero balance alarms = %+v", alarms)
	}
}

// balanceReader forwards to the merchant unchanged.
func TestBalanceReaderForwards(t *testing.T) {
	m := &balanceMerchant{balances: map[string]uint64{"https://mint.z": 42}}
	got := balanceReader{m: m}.GetAllMintBalances()
	if got["https://mint.z"] != 42 {
		t.Fatalf("forwarded balances = %v", got)
	}
}

var _ = time.Now
