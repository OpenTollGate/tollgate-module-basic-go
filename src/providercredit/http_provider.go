package providercredit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// redactedToken is what a secret is replaced with in any text this package
// produces.
const redactedToken = "[REDACTED]"

// Redact replaces every occurrence of the given secret in s. Callers use it on
// anything that could have picked up provider credentials (error text, log
// lines, debug dumps). An empty secret is a no-op so a missing credential is
// not rewritten into a marker.
func Redact(s, secret string) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, redactedToken)
}

// Credentials is the per-line bearer credential. Its String method is
// deliberately redacted so that %v, %s and log.Printf can never leak it.
type Credentials struct {
	IMSI  string
	Token string
}

// String implements fmt.Stringer with both fields redacted.
func (c Credentials) String() string {
	return "Credentials{imsi:" + redactedToken + " token:" + redactedToken + "}"
}

// GoString implements fmt.GoStringer, so %#v is redacted too.
func (c Credentials) GoString() string { return c.String() }

// loadCredentials reads the credential file at call time. The file is JSON:
// {"imsi":"...","token":"..."}. Errors name the path only in the caller's
// domain, never the contents.
func loadCredentials(path string) (Credentials, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- path is operator configuration
	if err != nil {
		return Credentials{}, fmt.Errorf("%w: credential file is unreadable", ErrProviderUnavailable)
	}
	var raw struct {
		IMSI  string `json:"imsi"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return Credentials{}, fmt.Errorf("%w: credential file is not the expected JSON", ErrProviderUnavailable)
	}
	raw.IMSI = strings.TrimSpace(raw.IMSI)
	raw.Token = strings.TrimSpace(raw.Token)
	if raw.IMSI == "" || raw.Token == "" {
		return Credentials{}, fmt.Errorf("%w: credential file is missing a field", ErrProviderUnavailable)
	}
	return Credentials{IMSI: raw.IMSI, Token: raw.Token}, nil
}

// HTTPProvider is the real Provider: silent.link's top-up API for creation, its
// BTCPay processor for public invoice status, and checkbalance for the balance
// that decides whether money arrived.
type HTTPProvider struct {
	cfg    Config
	client *http.Client
	creds  func() (Credentials, error)
	now    func() time.Time
}

// NewHTTPProvider builds the real provider. Credentials are read from
// cfg.CredentialFile on every call, so rotating the file needs no restart.
func NewHTTPProvider(cfg Config) (*HTTPProvider, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	timeout := DefaultHTTPTimeout
	if cfg.HTTPTimeoutSeconds > 0 {
		timeout = time.Duration(cfg.HTTPTimeoutSeconds) * time.Second
	}
	return &HTTPProvider{
		cfg:    cfg,
		client: &http.Client{Timeout: timeout},
		creds:  func() (Credentials, error) { return loadCredentials(cfg.CredentialFile) },
		now:    time.Now,
	}, nil
}

const (
	maxProviderBody = 64 << 10
	// defaultInvoiceTTL is used when the provider does not state an expiry.
	defaultInvoiceTTL = 15 * time.Minute
)

// CreateInvoice asks the provider for a BOLT11 invoice for amountMicroUSD.
func (p *HTTPProvider) CreateInvoice(ctx context.Context, amountMicroUSD uint64) (Invoice, error) {
	if amountMicroUSD == 0 {
		return Invoice{}, fmt.Errorf("%w: amount must be positive", ErrAmountFormat)
	}
	creds, err := p.creds()
	if err != nil {
		return Invoice{}, err
	}
	form := url.Values{}
	form.Set("imsi", creds.IMSI)
	form.Set("amount", FormatFiatUSD(amountMicroUSD))
	form.Set("currency", "USD")
	endpoint := strings.TrimRight(p.cfg.APIBaseURL, "/") + "/api/v1/topup"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Invoice{}, p.wrap(err, creds)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	body, err := p.do(req, creds)
	if err != nil {
		return Invoice{}, err
	}
	var created struct {
		Data struct {
			ID      string `json:"id"`
			Invoice string `json:"invoice"`
			Bolt11  string `json:"bolt11"`
			Expiry  int64  `json:"expiry"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		return Invoice{}, p.wrap(err, creds)
	}
	id := strings.TrimSpace(created.Data.ID)
	if !validInvoiceID(id) {
		return Invoice{}, fmt.Errorf("%w: provider returned no usable invoice id", ErrProviderUnavailable)
	}
	inv := Invoice{ID: id, Bolt11: firstNonEmpty(created.Data.Bolt11, created.Data.Invoice)}
	if created.Data.Expiry > 0 {
		inv.ExpiresAt = time.Unix(created.Data.Expiry, 0).UTC()
	} else {
		inv.ExpiresAt = p.now().Add(defaultInvoiceTTL).UTC()
	}
	return inv, nil
}

// InvoiceStatus reads the public status endpoint. No credential is needed
// here, so a broken credential file must not block reconciliation.
func (p *HTTPProvider) InvoiceStatus(ctx context.Context, invoiceID string) (Status, error) {
	if !validInvoiceID(invoiceID) {
		return Status{}, fmt.Errorf("%w: invoice id is not acceptable", ErrAmountFormat)
	}
	endpoint := strings.TrimRight(p.cfg.BTCPayBaseURL, "/") + "/i/" + url.PathEscape(invoiceID) + "/BTC-LN/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Status{}, p.wrap(err, Credentials{})
	}
	req.Header.Set("Accept", "application/json")
	body, err := p.doPublic(req)
	if err != nil {
		return Status{}, err
	}
	// Numbers arrive as JSON floats on this endpoint; decode them as raw
	// messages and convert through the decimal parser, never via float64.
	var wire struct {
		Address        string          `json:"address"`
		Status         string          `json:"status"`
		OrderAmountRaw json.RawMessage `json:"orderAmountFiat"`
		PaidRaw        json.RawMessage `json:"paid"`
		DueRaw         json.RawMessage `json:"due"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return Status{}, p.wrap(err, Credentials{})
	}
	paid, err := rawMicro(wire.PaidRaw)
	if err != nil {
		return Status{}, err
	}
	due, err := rawMicro(wire.DueRaw)
	if err != nil {
		return Status{}, err
	}
	return Status{
		ID:           invoiceID,
		State:        strings.TrimSpace(wire.Status),
		PaidMicroUSD: paid,
		DueMicroUSD:  due,
	}, nil
}

// BalanceMicroUSD reads the provider's balance for this line and floors it to
// micro-USD. This is the single authority on whether a payment arrived.
func (p *HTTPProvider) BalanceMicroUSD(ctx context.Context) (uint64, error) {
	creds, err := p.creds()
	if err != nil {
		return 0, err
	}
	payload, err := json.Marshal(map[string]string{"imsi": creds.IMSI, "token": creds.Token})
	if err != nil {
		return 0, p.wrap(err, creds)
	}
	endpoint := strings.TrimRight(p.cfg.APIBaseURL, "/") + "/api/v1/checkbalance"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return 0, p.wrap(err, creds)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	body, err := p.do(req, creds)
	if err != nil {
		return 0, err
	}
	var wire struct {
		Data struct {
			Balance json.RawMessage `json:"BALANCE"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return 0, p.wrap(err, creds)
	}
	return rawMicro(wire.Data.Balance)
}

// do performs an authenticated request and returns the body, mapping every
// failure onto ErrProviderUnavailable with credentials redacted.
func (p *HTTPProvider) do(req *http.Request, creds Credentials) ([]byte, error) {
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, p.wrap(err, creds)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProviderBody))
	if err != nil {
		return nil, p.wrap(err, creds)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%w: provider answered status %d", ErrProviderUnavailable, resp.StatusCode)
	}
	return body, nil
}

// doPublic is do without credentials to redact.
func (p *HTTPProvider) doPublic(req *http.Request) ([]byte, error) {
	return p.do(req, Credentials{})
}

// wrap converts any error into ErrProviderUnavailable with both credential
// fields redacted out of the text. The underlying text is otherwise preserved
// so operators can see status codes and transport failures.
//
// A net/http transport error is unwrapped to its cause first: *url.Error
// renders the full request URL, and a URL is exactly where a credential can
// hide (userinfo, a query string, a tokenised path). Operators do not need the
// URL to know the call failed — they configured it.
func (p *HTTPProvider) wrap(err error, creds Credentials) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}
	msg := err.Error()
	msg = Redact(msg, creds.Token)
	msg = Redact(msg, creds.IMSI)
	msg = Redact(msg, url.QueryEscape(creds.Token))
	msg = Redact(msg, url.QueryEscape(creds.IMSI))
	return fmt.Errorf("%w: %s", ErrProviderUnavailable, msg)
}

// rawMicro converts a JSON value that may be a decimal string or a JSON number
// into micro-USD, flooring. Absent values are zero.
func rawMicro(raw json.RawMessage) (uint64, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0, fmt.Errorf("%w: amount field is not a string", ErrAmountFormat)
		}
		return ParseDecimalMicro(s)
	}
	return ParseDecimalMicro(trimmed)
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// validInvoiceID bounds what this package will put in a URL path or a durable
// record key.
func validInvoiceID(s string) bool {
	if len(s) == 0 || len(s) > 256 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == ':', r == '@':
		default:
			return false
		}
	}
	return true
}
