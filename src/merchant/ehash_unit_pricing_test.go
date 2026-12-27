package merchant

import (
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// hashpoolEpochUnit is a real unit string read from mint.hashpool.dev/v1/info.
// It is ~90 characters and changes every mining epoch, which is the whole
// reason a closed unit whitelist cannot describe it.
const hashpoolEpochUnit = "hash_0219004a47ba57c5ab411ac50c223c287ff673385c09141108549da9d413213bbd_1883276439067173"

// A gateway configured for a hashpool mint must be able to price a token in
// that mint's epoch unit at all. Before this the pricing gate compared the
// token's unit against the mint's configured unit and refused on any
// mismatch — correct for catching a mispriced mb/sat mixup, but it also meant
// an epoch unit could never be priced even when the operator declared it.
//
// The arithmetic itself is the open question (an epoch unit's value is a
// claim on mining reward, not a fixed quantity of sats), so this asserts only
// what is unambiguous: a token whose unit MATCHES the configured unit is
// priced, and a token whose unit does not match is refused.
func TestCalculateAllotment_PricesMatchingEpochUnit(t *testing.T) {
	m := &Merchant{
		config: &config_manager.Config{
			Metric:   "milliseconds",
			StepSize: 60000,
			AcceptedMints: []config_manager.MintConfig{
				{
					URL:          "https://mint.hashpool.dev",
					PricePerStep: 1,
					Unit:         hashpoolEpochUnit,
				},
			},
		},
	}

	allotment, err := m.calculateAllotmentForUnit(10, hashpoolEpochUnit, "https://mint.hashpool.dev")
	if err != nil {
		t.Fatalf("a token in the mint's own configured unit must be priceable, got: %v", err)
	}
	if want := uint64(10 * 60000); allotment != want {
		t.Fatalf("allotment = %d, want %d (10 steps x 60s)", allotment, want)
	}
}

// The epoch unit must not be confused with sat. A sat token presented to a
// hashpool-configured mint is a different thing, and pricing it as if it were
// an epoch claim is the mispricing the unit gate exists to stop.
func TestCalculateAllotment_RefusesSatTokenAgainstEpochMint(t *testing.T) {
	m := &Merchant{
		config: &config_manager.Config{
			Metric:   "milliseconds",
			StepSize: 60000,
			AcceptedMints: []config_manager.MintConfig{
				{
					URL:          "https://mint.hashpool.dev",
					PricePerStep: 1,
					Unit:         hashpoolEpochUnit,
				},
			},
		},
	}

	if _, err := m.calculateAllotmentForUnit(10, "sat", "https://mint.hashpool.dev"); err == nil {
		t.Fatal("a sat token must not be priced against a mint configured for an epoch unit")
	}
}

// And the reverse: an epoch-unit token presented to a satoshi mint is refused.
// This is the direction that matters for a gateway that has never heard of
// hashpool — it should say no, in words, rather than divide an epoch claim by
// a satoshi price.
func TestCalculateAllotment_RefusesEpochTokenAgainstSatMint(t *testing.T) {
	m := &Merchant{
		config: &config_manager.Config{
			Metric:   "milliseconds",
			StepSize: 60000,
			AcceptedMints: []config_manager.MintConfig{
				// Empty Unit means sat, the pre-existing config contract.
				{URL: "https://mint.example", PricePerStep: 1},
			},
		},
	}

	if _, err := m.calculateAllotmentForUnit(10, hashpoolEpochUnit, "https://mint.example"); err == nil {
		t.Fatal("an epoch-unit token must not be priced against a satoshi mint")
	}
}
