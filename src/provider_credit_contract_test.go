package main

import (
	"math"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/providercredit"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// The provider-credit money contract, fenced across the one duplication it has.
//
// Amounts and sizes are declared ONCE, in src/providercredit/money.go: integer
// micro-USD and the decimal megabyte. config_manager cannot import that package
// (config_manager is a module the root module requires, so the edge would be a
// module cycle) and copies the two constants instead. Per the environment-truth
// doctrine, a copy that cannot be removed gets a fence that EXECUTES both sides
// and compares — never two declarations trusted to stay in step by convention.
//
// The comparison is behavioural, not textual: it walks the exact boundary at
// which providercredit refuses to convert a payment to bytes and requires
// config_manager's validation to refuse on the same side of it. A drift in
// either constant (1_000_000 -> 1_048_576 for "megabyte", or micro-USD moving
// to 10^8) moves the boundary on one side and fails here.
func TestProviderTopupConfigValidationMatchesProviderCreditMoneyMath(t *testing.T) {
	const price = uint64(1100) // micro-USD per MB: the shipped example price

	// The largest amount providercredit can convert without wrapping uint64:
	// MB(amount, price) * BytesPerMB must fit. Derived from the package's own
	// exported symbols, so it tracks them rather than restating them.
	maxMB := math.MaxUint64 / providercredit.BytesPerMB
	maxAmount := maxMB * price

	base := config_manager.ProviderTopupConfig{
		Enabled:             true,
		Provider:            "silentlink",
		BTCPayBaseURL:       "https://processor.silent.link",
		APIBaseURL:          "https://silent.link",
		CredentialFile:      "/etc/tollgate/silentlink-line.json",
		StateFile:           "/etc/tollgate/provider_topup_state.json",
		PricePerMBMicroUSD:  price,
		MinAmountMicroUSD:   50_000,
		MaxAmountMicroUSD:   maxAmount,
		PollIntervalSeconds: 5,
		CreditWaitSeconds:   180,
	}

	// The boundary itself converts: both sides accept it.
	if _, err := providercredit.Bytes(maxMB); err != nil {
		t.Fatalf("providercredit.Bytes(%d) refused the derived maximum: %v", maxMB, err)
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("config_manager refused max_amount_micro_usd=%d, which providercredit can still convert: %v", maxAmount, err)
	}

	// One byte past it, providercredit refuses and so must config_manager.
	if _, err := providercredit.Bytes(maxMB + 1); err == nil {
		t.Fatalf("providercredit.Bytes(%d) accepted an allotment past the uint64 boundary", maxMB+1)
	}
	over := base
	over.MaxAmountMicroUSD = maxAmount + price // one more MB than fits
	if err := over.Validate(); err == nil {
		t.Fatal("config_manager accepted a max_amount_micro_usd whose byte conversion providercredit refuses: the two money conventions have drifted")
	}

	// And the unit is a decimal megabyte: one MB at one micro-USD per MB is
	// exactly BytesPerMB bytes. This is the arithmetic all three modules'
	// pricing documents call "mb".
	bytes, err := providercredit.Bytes(1)
	if err != nil {
		t.Fatalf("providercredit.Bytes(1): %v", err)
	}
	if bytes != providercredit.BytesPerMB {
		t.Fatalf("Bytes(1) = %d, want BytesPerMB (%d)", bytes, providercredit.BytesPerMB)
	}
	if bytes != 1_000_000 {
		t.Fatalf("BytesPerMB = %d, want the decimal megabyte 1000000", bytes)
	}
}
