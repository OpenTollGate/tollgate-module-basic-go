package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/providercredit"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// The `/provider-invoice` surface.
//
// It is `/ln-invoice` with the quote provider swapped: the customer pays the
// upstream provider's OWN BOLT11 invoice and this router grants access once the
// provider's balance has risen by the amount paid (see src/providercredit for
// the state machine and the exactly-once discipline). Nothing here mints
// ecash, so there is no mint round trip — but there IS a third party, and the
// two properties that follow from that are:
//
//   - the endpoint must never become a loop against that third party, so the
//     POST goes through the same quote-creation quota `/ln-invoice` uses;
//   - the credential file's contents, the IMSI, the token and the provider's
//     raw response body never appear in a response, a log line or an error
//     string. Every provider error is already wrapped with static text by
//     src/providercredit; this file never formats one into a reply.
//
// Construction is LAZY and gated on config: a disabled feature must not open a
// credential file or start a goroutine, so the Manager does not exist until the
// first request that needs it, on a router whose operator enabled it.

const (
	// codeProviderDisabled is the refusal for every provider-credit route while
	// provider_topup.enabled is false. The pinned portal already parses
	// status/error/code/retry_after, so a disabled feature is a normal answer
	// rather than a 404 it would report as a bug.
	codeProviderDisabled = "provider-disabled"
	// codeProviderAmountOutOfRange refuses a payment outside the configured
	// bounds BEFORE any provider call is made.
	codeProviderAmountOutOfRange = "provider-amount-out-of-range"
	// codeProviderInvoiceOpen refuses a second invoice while one is still open
	// for the router: one customer, one invoice, no double charge.
	codeProviderInvoiceOpen = "provider-invoice-open"
	// codeProviderUnavailable reports that the provider (or the feature's own
	// construction) could not be reached. Retryable, and says nothing about why
	// beyond a static message.
	codeProviderUnavailable = "provider-unavailable"
	// codeProviderBusy reports a provider that answered with backpressure.
	codeProviderBusy = "provider-busy"
	// codeProviderUnknownInvoice answers a poll for an id this router does not
	// hold — or holds for a different client. It is deliberately the same
	// answer in both cases: a poll must not reveal another device's invoice.
	codeProviderUnknownInvoice = "provider-unknown-invoice"

	// maxProviderInvoiceBodyBytes mirrors the /ln-invoice bound: the request is
	// ~80 bytes and a caller must not be able to stream an arbitrary body (and
	// so an arbitrary allocation) into the router.
	maxProviderInvoiceBodyBytes = 8 << 10
)

// providerInvoiceRequest is the POST body. AmountUSD is a STRING because the
// decimal is parsed in integer micro-USD (providercredit.ParseDecimalMicro): a
// JSON number would arrive as float64 and a float cannot represent a cent
// exactly, which is not acceptable for a value that decides whether a customer
// gets access.
type providerInvoiceRequest struct {
	AmountUSD string `json:"amount_usd"`
	// Mac is accepted for wire compatibility with the portal and deliberately
	// ignored: identity comes from the socket (clientIdentity), exactly as on
	// /ln-invoice. The field is kept so the request still decodes.
	Mac string `json:"mac"`
}

// providerInvoiceResponse is the reply shape. It carries the refusal fields the
// shipped portal parses (status/error/code/retry_after) plus the quote fields
// `/ln-invoice` uses, so a portal can treat the two endpoints alike.
type providerInvoiceResponse struct {
	Status  int    `json:"status"`
	Quote   string `json:"quote,omitempty"`
	Invoice string `json:"invoice,omitempty"`
	// AmountUSD echoes the requested amount as a decimal string, the same
	// spelling the request used.
	AmountUSD string `json:"amount_usd,omitempty"`
	Expiry    uint64 `json:"expiry,omitempty"`
	State     string `json:"state,omitempty"`
	// AccessGranted and Allotment mirror the /ln-invoice status poll.
	AccessGranted bool   `json:"access_granted"`
	Allotment     uint64 `json:"allotment,omitempty"`
	Metric        string `json:"metric,omitempty"`
	// OperatorAction tells an operator (or a support script) that a payment
	// needs reconciling by hand: the grant was interrupted or failed after the
	// point of no return.
	OperatorAction bool   `json:"operator_action,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Error          string `json:"error,omitempty"`
	Code           string `json:"code,omitempty"`
	RetryAfter     int    `json:"retry_after,omitempty"`
}

// writeProviderRefusal answers a `/provider-invoice` request with the refusal
// shape the portal already understands.
func writeProviderRefusal(w http.ResponseWriter, status int, code, message string, retryAfter int) {
	w.Header().Set("Content-Type", "application/json")
	if retryAfter > 0 {
		w.Header().Set("Retry-After", providerRetryAfterHeader(retryAfter))
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(providerInvoiceResponse{
		Status:     0,
		Error:      message,
		Code:       code,
		RetryAfter: retryAfter,
	})
}

// providerRetryAfterHeader renders the Retry-After header value (a decimal
// seconds count).
func providerRetryAfterHeader(seconds int) string {
	return fmt.Sprintf("%d", seconds)
}

// handleProviderInvoiceRoute is the `/provider-invoice` entry point. It mirrors
// handleLNInvoiceRoute: the POST (quote creation) is quota'd because it makes a
// third party work; the GET (status poll) is not, because it is the loop a
// paying customer sits in front of.
func handleProviderInvoiceRoute(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		quoteCreateQuotaMiddleware(handleProviderInvoicePost)(w, r)
		return
	}
	handleProviderInvoiceGet(w, r)
}

// providerTopupConfig returns this router's provider-credit section, or a
// disabled section when there is no config at all (a test process, or a boot
// that has not reached the config yet). Disabled is the safe answer: nothing is
// constructed and the route refuses.
func providerTopupConfig() config_manager.ProviderTopupConfig {
	if configManager != nil {
		if cfg := configManager.GetConfig(); cfg != nil {
			return cfg.ProviderTopup
		}
	}
	if mainConfig != nil {
		return mainConfig.ProviderTopup
	}
	return config_manager.ProviderTopupConfig{}
}

// providerCreditConfig maps the operator's config section onto the package's
// own Config. The two are separate types on purpose: config_manager must not
// depend on the feature package (it is a module this root module requires), so
// the translation lives here.
func providerCreditConfig(cfg config_manager.ProviderTopupConfig) providercredit.Config {
	return providercredit.Config{
		Enabled:             cfg.Enabled,
		Provider:            cfg.Provider,
		BTCPayBaseURL:       cfg.BTCPayBaseURL,
		APIBaseURL:          cfg.APIBaseURL,
		CredentialFile:      cfg.CredentialFile,
		PricePerMBMicroUSD:  cfg.PricePerMBMicroUSD,
		MinAmountMicroUSD:   cfg.MinAmountMicroUSD,
		MaxAmountMicroUSD:   cfg.MaxAmountMicroUSD,
		PollIntervalSeconds: cfg.PollIntervalSeconds,
		CreditWaitSeconds:   cfg.CreditWaitSeconds,
		StateFile:           cfg.StateFile,
	}
}

func providerPollIntervalSeconds(cfg config_manager.ProviderTopupConfig) int {
	return int(providerCreditConfig(cfg).PollInterval() / time.Second)
}

// merchantGranter adapts the merchant provider to providercredit.Granter. It is
// the same seam `/ln-invoice` uses for RequestLightningInvoice: resolve the
// merchant through the provider on every call, so a merchant swap (a wallet
// that came up after boot) is picked up without rebuilding the feature.
type merchantGranter struct{}

func (merchantGranter) GrantAllotment(macAddress string, allotment uint64) error {
	if merchantProvider == nil || merchantProvider.inner == nil {
		return errors.New("provider credit: the merchant is not available on this router")
	}
	inner := merchantProvider.inner.GetMerchant()
	if inner == nil {
		return errors.New("provider credit: the merchant is not available on this router")
	}
	return inner.GrantAllotment(macAddress, allotment)
}

// buildProviderCreditManager is the real construction. It is a variable so a
// test can prove the disabled path never constructs anything, and can install a
// fake provider without a network.
var buildProviderCreditManager = func(cfg config_manager.ProviderTopupConfig) (*providercredit.Manager, error) {
	pc := providerCreditConfig(cfg)
	provider, err := providercredit.NewHTTPProvider(pc)
	if err != nil {
		return nil, err
	}
	store, err := providercredit.OpenStore(cfg.StateFile)
	if err != nil {
		return nil, err
	}
	return providercredit.NewWithProviderFactory(pc, provider, store, merchantGranter{}, func(next providercredit.Config) (providercredit.Provider, error) {
		return providercredit.NewHTTPProvider(next)
	})
}

// providerCreditManager lazily holds the constructed Manager. One mutex covers
// both the pointer and construction, so two concurrent first requests build one
// Manager (a second Store on the same file would block on its own lock and
// answer a spurious "unavailable").
var providerCreditManager struct {
	mu      sync.Mutex
	manager *providercredit.Manager
	err     error
	built   bool
}

// getProviderCreditManager returns the Manager for an enabled feature,
// constructing it on first use. A construction failure is remembered: retrying
// it on every poll would re-open files and re-log the same failure at the
// poll's cadence. The cached Manager does NOT pin money/timing configuration:
// each request passes one live snapshot to RequestInvoiceWithConfig or
// PollWithConfig, and provider-facing edits rebuild the wire client under the
// Manager's operation lock.
func getProviderCreditManager(cfg config_manager.ProviderTopupConfig) (*providercredit.Manager, error) {
	providerCreditManager.mu.Lock()
	defer providerCreditManager.mu.Unlock()

	if providerCreditManager.built {
		return providerCreditManager.manager, providerCreditManager.err
	}
	m, err := buildProviderCreditManager(cfg)
	providerCreditManager.manager = m
	providerCreditManager.err = err
	providerCreditManager.built = true
	if err != nil {
		// Logged once, and only ever with the package's static error text: it
		// names no path contents, no IMSI and no token.
		mainLogger.WithError(err).Error("provider credit is enabled but could not be constructed; /provider-invoice will refuse with provider-unavailable until it can be")
		return nil, err
	}
	mainLogger.Info("provider credit is enabled: /provider-invoice is live")
	return m, nil
}

// resetProviderCreditManager drops the cached construction. It exists for tests;
// runtime config edits do not need it because every operation pins the live
// section explicitly.
func resetProviderCreditManager() {
	providerCreditManager.mu.Lock()
	defer providerCreditManager.mu.Unlock()
	providerCreditManager.manager = nil
	providerCreditManager.err = nil
	providerCreditManager.built = false
}

// handleProviderInvoicePost creates one provider invoice for the client at the
// other end of the socket.
func handleProviderInvoicePost(w http.ResponseWriter, r *http.Request) {
	cfg := providerTopupConfig()
	if !cfg.Enabled {
		writeProviderRefusal(w, http.StatusForbidden, codeProviderDisabled,
			"Provider top-up is not enabled on this TollGate.", 0)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProviderInvoiceBodyBytes))
	if err != nil {
		mainLogger.WithError(err).Warn("Rejected oversized /provider-invoice request body")
		writeProviderRefusal(w, http.StatusRequestEntityTooLarge, codeRequestTooLarge,
			"Request body too large.", 0)
		return
	}

	var req providerInvoiceRequest
	if err := json.Unmarshal(body, &req); err != nil {
		mainLogger.WithError(err).Warn("Rejected malformed /provider-invoice request body")
		writeProviderRefusal(w, http.StatusBadRequest, "invalid-request",
			"invalid request body", 0)
		return
	}

	amountMicroUSD, err := providercredit.ParseDecimalMicro(req.AmountUSD)
	if err != nil {
		// A missing, empty or unparseable amount is a client error, not a
		// provider one: say so without echoing the input.
		writeProviderRefusal(w, http.StatusBadRequest, "invalid-request",
			"amount_usd must be a decimal USD string, for example \"1.50\"", 0)
		return
	}

	// Range is checked against the CONFIG before anything is constructed or any
	// provider call is made: an out-of-range payment must cost nothing.
	if !cfg.AmountInRange(amountMicroUSD) {
		writeProviderRefusal(w, http.StatusBadRequest, codeProviderAmountOutOfRange,
			fmt.Sprintf("Amount out of range: this TollGate accepts between %s and %s USD.",
				providercredit.FormatFiatUSD(cfg.MinAmountMicroUSD),
				providercredit.FormatFiatUSD(cfg.MaxAmountMicroUSD)), 0)
		return
	}

	macAddress, err := clientIdentity(w, r, req.Mac)
	if err != nil {
		mainLogger.WithError(err).WithField("remote_addr", r.RemoteAddr).
			Warn("Refusing provider invoice: the client has no resolvable identity")
		writeProviderRefusal(w, http.StatusBadRequest, errDeviceUnresolvedCode,
			deviceUnresolvedMessage, 0)
		return
	}

	manager, err := getProviderCreditManager(cfg)
	if err != nil {
		writeProviderRefusal(w, http.StatusServiceUnavailable, codeProviderUnavailable,
			"Provider top-up is temporarily unavailable on this TollGate — please retry in a minute.", 60)
		return
	}

	invoice, err := manager.RequestInvoiceWithConfig(r.Context(), providerCreditConfig(cfg), macAddress, amountMicroUSD)
	if err != nil {
		switch {
		case errors.Is(err, providercredit.ErrAmountOutOfRange):
			writeProviderRefusal(w, http.StatusBadRequest, codeProviderAmountOutOfRange,
				"Amount out of range for this TollGate.", 0)
		case errors.Is(err, providercredit.ErrInvoiceOpen):
			writeProviderRefusal(w, http.StatusConflict, codeProviderInvoiceOpen,
				"A provider invoice is already open for this TollGate — pay it or let it expire before starting another.", providerPollIntervalSeconds(cfg))
		case errors.Is(err, providercredit.ErrProviderUnavailable):
			// Static text only: the wrapped error names no credential and no
			// provider body, and it must not reach the wire regardless.
			mainLogger.WithError(err).Warn("Provider credit: the provider did not answer an invoice request")
			writeProviderRefusal(w, http.StatusServiceUnavailable, codeProviderUnavailable,
				"The provider did not answer — please retry in a minute.", 60)
		case errors.Is(err, providercredit.ErrCreditBelowOneMB):
			writeProviderRefusal(w, http.StatusBadRequest, codeProviderAmountOutOfRange,
				"Amount out of range: too small to buy one megabyte at this TollGate's price.", 0)
		default:
			mainLogger.WithError(err).Warn("Provider credit: could not create an invoice")
			writeProviderRefusal(w, http.StatusBadGateway, codeProviderUnavailable,
				"The provider could not create an invoice — please retry in a minute.", 60)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(providerInvoiceResponse{
		Status:        1,
		Quote:         invoice.ID,
		Invoice:       invoice.Bolt11,
		AmountUSD:     providercredit.FormatFiatUSD(amountMicroUSD),
		Expiry:        uint64(invoice.ExpiresAt.Unix()),
		State:         string(providercredit.RecordCreated),
		AccessGranted: false,
		Metric:        "bytes",
	})
}

// handleProviderInvoiceGet advances one provider invoice and reports the
// resulting outcome. The poll is what drives the state machine: it reads the
// provider's status, compares the balance against the pre-payment baseline, and
// only then asks the merchant to grant.
func handleProviderInvoiceGet(w http.ResponseWriter, r *http.Request) {
	cfg := providerTopupConfig()
	if !cfg.Enabled {
		writeProviderRefusal(w, http.StatusForbidden, codeProviderDisabled,
			"Provider top-up is not enabled on this TollGate.", 0)
		return
	}

	invoiceID := strings.TrimSpace(r.URL.Query().Get("id"))
	if invoiceID == "" {
		writeProviderRefusal(w, http.StatusBadRequest, "invalid-request",
			"id is required", 0)
		return
	}

	// The poll is authorised against the socket-derived identity, like
	// /ln-invoice: a quote is only readable by the device that created it.
	macAddress, err := clientIdentity(w, r, "")
	if err != nil {
		mainLogger.WithError(err).WithField("remote_addr", r.RemoteAddr).
			Warn("Refusing provider invoice poll: the client has no resolvable identity")
		writeProviderRefusal(w, http.StatusBadRequest, errDeviceUnresolvedCode,
			deviceUnresolvedMessage, 0)
		return
	}

	manager, err := getProviderCreditManager(cfg)
	if err != nil {
		writeProviderRefusal(w, http.StatusServiceUnavailable, codeProviderUnavailable,
			"Provider top-up is temporarily unavailable on this TollGate — please retry in a minute.", 60)
		return
	}

	// Ownership first, and without a provider call: the record names the MAC the
	// quote was bound to. A mismatch is answered exactly like an unknown id so a
	// poll cannot be used to enumerate other devices' invoices.
	record, err := manager.Record(invoiceID)
	if err != nil {
		writeProviderRefusal(w, http.StatusNotFound, codeProviderUnknownInvoice,
			"Unknown provider invoice.", 0)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(record.MacAddress), strings.TrimSpace(macAddress)) {
		mainLogger.WithFields(map[string]interface{}{
			"invoice":  invoiceID,
			"mac_from": record.MacAddress,
			"mac_poll": macAddress,
		}).Warn("Refused a provider invoice poll from a different client")
		writeProviderRefusal(w, http.StatusNotFound, codeProviderUnknownInvoice,
			"Unknown provider invoice.", 0)
		return
	}

	outcome, err := manager.PollWithConfig(r.Context(), providerCreditConfig(cfg), invoiceID)
	if err != nil {
		// A provider that does not answer changes nothing: the record stays where
		// it was and the poll is retried. Never a 500 — the customer's screen must
		// keep showing "waiting", not "broken".
		if errors.Is(err, providercredit.ErrProviderUnavailable) {
			mainLogger.WithError(err).WithField("invoice", invoiceID).
				Warn("Provider credit: the provider did not answer a status poll")
			writeProviderRefusal(w, http.StatusServiceUnavailable, codeProviderUnavailable,
				"The provider did not answer — please retry shortly.", providerPollIntervalSeconds(cfg))
			return
		}
		mainLogger.WithError(err).WithField("invoice", invoiceID).
			Warn("Provider credit: the poll could not advance this invoice")
		writeProviderRefusal(w, http.StatusBadGateway, codeProviderUnavailable,
			"The provider could not be checked — please retry shortly.", providerPollIntervalSeconds(cfg))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if outcome.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", providerRetryAfterHeader(outcome.RetryAfterSeconds))
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(providerInvoiceResponse{
		Status:         1,
		Quote:          outcome.InvoiceID,
		State:          string(outcome.State),
		AccessGranted:  outcome.AccessGranted,
		Allotment:      outcome.AllotmentBytes,
		Metric:         outcome.Metric,
		OperatorAction: outcome.OperatorAction,
		Reason:         outcome.Reason,
		RetryAfter:     outcome.RetryAfterSeconds,
	})
}
