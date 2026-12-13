package config_manager

import (
	"fmt"
	"math"
	"net/url"
	"strings"
)

// ProviderTopupConfig configures provider-funded credit: a customer pays the
// upstream provider's own invoice and this router grants access once the
// provider's balance rises (see src/providercredit for the state machine).
//
// It is OFF by default and inert until an operator opts in: no credential file
// is opened and no goroutine starts while Enabled is false. The credential file
// holds a per-line bearer credential and is read at call time — the IMSI and
// token never live in config.json.
type ProviderTopupConfig struct {
	Enabled       bool   `json:"enabled"`
	Provider      string `json:"provider"`
	BTCPayBaseURL string `json:"btcpay_base_url"`
	APIBaseURL    string `json:"api_base_url"`
	// CredentialFile is a PATH, never the credential: the file is JSON
	// {"imsi":...,"token":...} read on each provider call.
	CredentialFile string `json:"credential_file"`
	// StateFile is the durable purchase journal (atomic rename, one record per
	// provider invoice).
	StateFile           string `json:"state_file"`
	PricePerMBMicroUSD  uint64 `json:"price_per_mb_micro_usd"`
	MinAmountMicroUSD   uint64 `json:"min_amount_micro_usd"`
	MaxAmountMicroUSD   uint64 `json:"max_amount_micro_usd"`
	PollIntervalSeconds int    `json:"poll_interval_seconds"`
	CreditWaitSeconds   int    `json:"credit_wait_seconds"`
}

// The money conventions are declared ONCE, in src/providercredit/money.go:
// amounts are integer micro-USD (1 USD = 1_000_000) and a megabyte is the
// decimal 1_000_000 bytes the router's own pricing uses. This package cannot
// import that one — config_manager is a module the root module requires, so the
// edge would be a module cycle — so the two constants below are a copy, and
// src/provider_credit_contract_test.go in the root module fences them against
// the originals (the check executes both sides, per the environment-truth
// doctrine).
const (
	providerCreditMicroUSDPerUSD uint64 = 1_000_000
	providerCreditBytesPerMB     uint64 = 1_000_000
)

// Validate refuses a provider-credit configuration this feature cannot operate
// safely with. It is a no-op while Enabled is false: a disabled section is
// allowed to be partially filled in (an operator staging a rollout), and
// refusing it would break every existing config on upgrade.
//
// Every message is fixed text — no configured value (a path can name the
// credential file) is echoed into an error.
func (c ProviderTopupConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if !isHTTPSProviderURL(c.BTCPayBaseURL) {
		return fmt.Errorf("provider_topup: btcpay_base_url must be a non-empty https URL")
	}
	if !isHTTPSProviderURL(c.APIBaseURL) {
		return fmt.Errorf("provider_topup: api_base_url must be a non-empty https URL")
	}
	if strings.TrimSpace(c.CredentialFile) == "" {
		return fmt.Errorf("provider_topup: credential_file must be set when the feature is enabled")
	}
	// No default price on purpose: an enabled config with no explicit price
	// must fail here rather than silently price every megabyte at one
	// micro-dollar — a price is a business decision, not a fallback.
	if c.PricePerMBMicroUSD == 0 {
		return fmt.Errorf("provider_topup: price_per_mb_micro_usd must be greater than zero when the feature is enabled")
	}
	if c.MinAmountMicroUSD == 0 {
		return fmt.Errorf("provider_topup: min_amount_micro_usd must be greater than zero when the feature is enabled")
	}
	if c.MaxAmountMicroUSD < c.MinAmountMicroUSD {
		return fmt.Errorf("provider_topup: max_amount_micro_usd must be at least min_amount_micro_usd")
	}
	// The largest permitted payment must still convert to bytes without
	// wrapping uint64. This mirrors providercredit's own check (see the
	// constants above): a config that cannot convert is refused at load, not
	// discovered at the moment a customer has paid.
	maxMB := c.MaxAmountMicroUSD / c.PricePerMBMicroUSD
	if maxMB > math.MaxUint64/providerCreditBytesPerMB {
		return fmt.Errorf("provider_topup: max_amount_micro_usd overflows the byte conversion at this price")
	}
	if c.PollIntervalSeconds < 0 || c.CreditWaitSeconds < 0 {
		return fmt.Errorf("provider_topup: poll_interval_seconds and credit_wait_seconds must not be negative")
	}
	return nil
}

// AmountInRange reports whether a requested payment is within the configured
// bounds. Disabled or misconfigured sections answer false, which the HTTP
// surface turns into a refusal rather than a provider call.
func (c ProviderTopupConfig) AmountInRange(amountMicroUSD uint64) bool {
	return c.Enabled && amountMicroUSD >= c.MinAmountMicroUSD && amountMicroUSD <= c.MaxAmountMicroUSD
}

// isHTTPSProviderURL refuses anything that is not an absolute https URL with a
// host: provider traffic carries a bearer credential and must not travel in
// clear text.
func isHTTPSProviderURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") && u.Host != ""
}
