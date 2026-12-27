package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
)

type lnErrorMerchant struct {
	namedMerchant
	err error
}

func (m *lnErrorMerchant) RequestLightningInvoice(macAddress, mintURL string, amount uint64) (*merchant.LightningInvoice, error) {
	return nil, m.err
}

func withLnErrorMerchant(t *testing.T, err error) {
	t.Helper()
	old := merchantProvider
	merchantProvider = &merchantTypesProvider{inner: merchant.NewMutexMerchantProvider(&lnErrorMerchant{err: err})}
	t.Cleanup(func() { merchantProvider = old })
}

func TestLnInvoiceStructuredMintErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		wantRetry  int
	}{
		{
			name:       "mint invoice failure",
			err:        fmt.Errorf("%w: %s: %v", merchant.ErrMintInvoiceFailed, "https://mint.example", "HTTP 400: internal detail"),
			wantStatus: http.StatusBadGateway,
			wantCode:   "mint-invoice-failed",
		},
		{
			name:       "mint closing",
			err:        fmt.Errorf("%w: %s: %v", merchant.ErrMintClosing, "https://mint.example", "internal detail"),
			wantStatus: http.StatusBadGateway,
			wantCode:   "mint-closing",
		},
		{
			name:       "mint rate limited",
			err:        fmt.Errorf("%w: %s: %v", merchant.ErrMintRateLimited, "https://mint.example", "HTTP 429: internal detail"),
			wantStatus: http.StatusTooManyRequests,
			wantCode:   "mint-rate-limited",
			wantRetry:  5,
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useQuoteQuotaFixture(t, fmt.Sprintf("192.168.7.%d", 30+i), fmt.Sprintf("aa:bb:cc:11:22:%02x", 40+i))
			prevQuotas := quoteQuotas
			quoteQuotas = newQuoteQuotaState(defaultQuoteQuotaLimits())
			t.Cleanup(func() { quoteQuotas = prevQuotas })
			withLnErrorMerchant(t, tc.err)

			body := `{"amount":1,"mint_url":"https://mint.example"}`
			req := httptest.NewRequest(http.MethodPost, "/ln-invoice", strings.NewReader(body))
			req.RemoteAddr = fmt.Sprintf("192.168.7.%d:41234", 30+i)
			w := httptest.NewRecorder()
			HandleLightningInvoice(w, req)

			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.wantStatus, w.Body.String())
			}
			got := decodeLnInvoiceError(t, w)
			if got.Code != tc.wantCode {
				t.Errorf("code = %q, want %q", got.Code, tc.wantCode)
			}
			if got.RetryAfter != tc.wantRetry {
				t.Errorf("retry_after = %d, want %d", got.RetryAfter, tc.wantRetry)
			}
			if got.Error == "" {
				t.Errorf("missing human-readable error")
			}
			if strings.Contains(w.Body.String(), "internal detail") {
				t.Errorf("response leaked internal error detail: %s", w.Body.String())
			}
		})
	}
}

func TestLnInvoiceQuoteTableFullHasClearMessage(t *testing.T) {
	useQuoteQuotaFixture(t, "192.168.7.40", "aa:bb:cc:11:22:50")
	prevQuotas := quoteQuotas
	quoteQuotas = newQuoteQuotaState(defaultQuoteQuotaLimits())
	t.Cleanup(func() { quoteQuotas = prevQuotas })
	withLnErrorMerchant(t, fmt.Errorf("%w: active quotes", merchant.ErrTooManyQuotes))

	req := httptest.NewRequest(http.MethodPost, "/ln-invoice", strings.NewReader(`{"amount":1,"mint_url":"https://mint.example"}`))
	req.RemoteAddr = "192.168.7.40:41234"
	w := httptest.NewRecorder()
	HandleLightningInvoice(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 (body %s)", w.Code, w.Body.String())
	}
	got := decodeLnInvoiceError(t, w)
	if got.Code != "quote-table-full" || got.RetryAfter != 60 {
		t.Fatalf("code/retry = %q/%d, want quote-table-full/60", got.Code, got.RetryAfter)
	}
	if !strings.Contains(got.Error, "unpaid invoices") {
		t.Errorf("message should explain unpaid invoices, got %q", got.Error)
	}
}
