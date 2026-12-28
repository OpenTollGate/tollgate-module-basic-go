package providercredit

import (
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
)

// Config is the operator-facing configuration of this feature. It mirrors the
// provider_topup object in the router's config; this package validates it and
// never reads config files itself.
type Config struct {
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider,omitempty"`

	// BTCPayBaseURL serves the public invoice status endpoint.
	BTCPayBaseURL string `json:"btcpay_base_url,omitempty"`
	// APIBaseURL serves invoice creation and balance reads.
	APIBaseURL string `json:"api_base_url,omitempty"`

	// CredentialFile holds the per-line bearer credential as JSON
	// {"imsi":...,"token":...}. It is read at call time and never logged.
	CredentialFile string `json:"credential_file,omitempty"`

	PricePerMBMicroUSD uint64 `json:"price_per_mb_micro_usd,omitempty"`
	MinAmountMicroUSD  uint64 `json:"min_amount_micro_usd,omitempty"`
	MaxAmountMicroUSD  uint64 `json:"max_amount_micro_usd,omitempty"`

	PollIntervalSeconds int    `json:"poll_interval_seconds,omitempty"`
	CreditWaitSeconds   int    `json:"credit_wait_seconds,omitempty"`
	StateFile           string `json:"state_file,omitempty"`

	// HTTPTimeoutSeconds bounds every provider call. Zero means the default.
	HTTPTimeoutSeconds int `json:"http_timeout_seconds,omitempty"`
}

const (
	// DefaultHTTPTimeout bounds provider calls when the config does not say.
	DefaultHTTPTimeout = 20 * time.Second
	// DefaultPollInterval is the retry hint returned while an invoice is open.
	// The HTTP client, not a hidden goroutine, drives polling; this value makes
	// poll_interval_seconds an observable part of that contract.
	DefaultPollInterval = 5 * time.Second
	// DefaultCreditWait bounds how long credit_pending can remain open before
	// it becomes credit_unresolved for operator reconciliation.
	DefaultCreditWait = 180 * time.Second
)

// PollInterval returns the configured status-poll hint, or the safe default for
// a legacy/zero value.
func (c Config) PollInterval() time.Duration {
	if c.PollIntervalSeconds > 0 {
		return time.Duration(c.PollIntervalSeconds) * time.Second
	}
	return DefaultPollInterval
}

// CreditWait returns the configured bounded wait for provider credit, or the
// safe default for a legacy/zero value.
func (c Config) CreditWait() time.Duration {
	if c.CreditWaitSeconds > 0 {
		return time.Duration(c.CreditWaitSeconds) * time.Second
	}
	return DefaultCreditWait
}

// Validate refuses a configuration this feature cannot operate safely with.
// Every message is fixed text: no value from the config (which can name a
// credential file) is echoed into an error.
func (c Config) Validate() error {
	if !isHTTPSURL(c.BTCPayBaseURL) {
		return fmt.Errorf("%w: btcpay_base_url must be a non-empty https URL", ErrInvalidConfig)
	}
	if !isHTTPSURL(c.APIBaseURL) {
		return fmt.Errorf("%w: api_base_url must be a non-empty https URL", ErrInvalidConfig)
	}
	if strings.TrimSpace(c.CredentialFile) == "" {
		return fmt.Errorf("%w: credential_file must be set", ErrInvalidConfig)
	}
	if c.PricePerMBMicroUSD == 0 {
		return fmt.Errorf("%w: price_per_mb_micro_usd must be greater than zero", ErrInvalidConfig)
	}
	if c.MinAmountMicroUSD == 0 {
		return fmt.Errorf("%w: min_amount_micro_usd must be greater than zero", ErrInvalidConfig)
	}
	if c.MaxAmountMicroUSD < c.MinAmountMicroUSD {
		return fmt.Errorf("%w: max_amount_micro_usd must be at least min_amount_micro_usd", ErrInvalidConfig)
	}
	// The largest permitted payment must still convert to bytes without
	// wrapping uint64; a config that cannot is refused here, not at grant time.
	mb := c.MaxAmountMicroUSD / c.PricePerMBMicroUSD
	if mb > math.MaxUint64/BytesPerMB {
		return fmt.Errorf("%w: max_amount_micro_usd overflows the byte conversion at this price", ErrInvalidConfig)
	}
	if c.PollIntervalSeconds < 0 || c.CreditWaitSeconds < 0 || c.HTTPTimeoutSeconds < 0 {
		return fmt.Errorf("%w: durations must not be negative", ErrInvalidConfig)
	}
	return nil
}

// AmountInRange reports whether a requested payment is within bounds.
func (c Config) AmountInRange(amountMicroUSD uint64) bool {
	return amountMicroUSD >= c.MinAmountMicroUSD && amountMicroUSD <= c.MaxAmountMicroUSD
}

func isHTTPSURL(raw string) bool {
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
