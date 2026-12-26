package stealthssid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	// ErrSpendNotConfirmed is returned before any network call when the caller
	// did not explicitly confirm that the paid Routstr endpoint may be used.
	ErrSpendNotConfirmed = errors.New("Routstr suggestion request refused: paid Routstr spend was not explicitly confirmed")
	// ErrCapExceeded is returned when the request's maximum price exceeds the
	// configured cap.
	ErrCapExceeded = errors.New("Routstr suggestion request refused: maximum sats exceeds the configured cap")
	// ErrInsufficientBalance is returned when the configured balance checker
	// reports less than the reservation. Unknown balance is refused too.
	ErrInsufficientBalance = errors.New("Routstr suggestion request refused: insufficient or unknown balance")
	// ErrUnconfigured is returned when no paid endpoint/model is configured.
	ErrUnconfigured = errors.New("Routstr suggestions are not configured")
)

// BalanceChecker returns the currently spendable balance in sats. It is
// injected by the caller (controller wallet, Hermes lane, etc.) so this
// package never holds wallet keys or assumes a payment rail.
type BalanceChecker func(ctx context.Context) (uint64, error)

// RoutstrConfig is the on-demand paid suggestion backend. Nothing calls it at
// boot or during config apply; only an explicit operator action invokes
// Suggest. The API key is optional and should come from the controller's
// secret store, never from config.json in this package.
type RoutstrConfig struct {
	Endpoint   string
	Model      string
	APIKey     string
	MaxSats    uint64
	CachePath  string
	CacheTTL   time.Duration
	HTTPClient *http.Client
	Balance    BalanceChecker
	Now        func() time.Time
}

// RoutstrRequest is one explicit suggestion request. ConfirmedSpend must be
// true and EstimateSats must name the operator-visible cost estimate.
type RoutstrRequest struct {
	Count          int
	Style          string
	ConfirmedSpend bool
	// MaxSats is the operator-visible reservation for this request. Zero uses
	// the configured cap; a value above the cap is refused.
	MaxSats uint64
	// Forbidden names (current guest/private/operator-refused) are never
	// returned. They are not part of the prompt.
	Forbidden []string
	// BypassCache forces a fresh paid request (still requires confirmation).
	BypassCache bool
}

// RoutstrResult is the returned suggestion batch. Cached results report zero
// additional spend.
type RoutstrResult struct {
	Suggestions  []Suggestion `json:"suggestions"`
	Cached       bool         `json:"cached"`
	CostSats     uint64       `json:"cost_sats"`
	EstimateSats uint64       `json:"estimate_sats"`
	BalanceSats  uint64       `json:"balance_sats,omitempty"`
	Source       string       `json:"source"`
}

type cacheFile struct {
	CreatedAt time.Time    `json:"created_at"`
	SSIDs     []Suggestion `json:"suggestions"`
}

// Suggest performs an explicit, capped, balance-checked request to a paid
// Routstr-compatible OpenAI endpoint. It sends only a generic naming prompt:
// no neighbour SSIDs, location, MACs, router identity, or keys.
func (c *RoutstrConfig) Suggest(ctx context.Context, req RoutstrRequest) (RoutstrResult, error) {
	if !req.ConfirmedSpend {
		return RoutstrResult{}, ErrSpendNotConfirmed
	}
	if strings.TrimSpace(c.Endpoint) == "" || strings.TrimSpace(c.Model) == "" {
		return RoutstrResult{}, ErrUnconfigured
	}
	capSats := c.MaxSats
	if req.MaxSats > 0 {
		if capSats > 0 && req.MaxSats > capSats {
			return RoutstrResult{}, ErrCapExceeded
		}
		capSats = req.MaxSats
	}
	if capSats == 0 {
		return RoutstrResult{}, ErrCapExceeded
	}

	if !req.BypassCache {
		if cached, ok := c.readCache(req); ok {
			cached.Cached = true
			cached.CostSats = 0
			cached.EstimateSats = 0
			return cached, nil
		}
	}

	if c.Balance == nil {
		return RoutstrResult{}, fmt.Errorf("%w: no balance checker configured", ErrInsufficientBalance)
	}
	balance, err := c.Balance(ctx)
	if err != nil {
		return RoutstrResult{}, fmt.Errorf("%w: %v", ErrInsufficientBalance, err)
	}
	if balance < capSats {
		return RoutstrResult{}, fmt.Errorf("%w: balance %d sats < reservation %d sats", ErrInsufficientBalance, balance, capSats)
	}

	count := req.Count
	if count <= 0 {
		count = 5
	}
	if count > 10 {
		count = 10
	}
	style := strings.TrimSpace(req.Style)
	if style == "" {
		style = "ordinary home/office WiFi names"
	}
	// The prompt contains only operator-chosen style and count. Never embed
	// scan results, SSIDs, locations, or identity here.
	prompt := fmt.Sprintf("Generate %d short, ordinary-looking %s for a WiFi guest network. "+
		"Return only one SSID per line, no numbering or commentary. Each must be 4-24 characters, "+
		"use letters/digits/hyphen, and must not mention any payment, toll, bitcoin, or brand name.", count, style)
	body := map[string]interface{}{
		"model": c.Model,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
		"max_tokens":  120,
		"temperature": 0.8,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return RoutstrResult{}, fmt.Errorf("marshal Routstr request: %w", err)
	}
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.Endpoint, "/")+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return RoutstrResult{}, fmt.Errorf("build Routstr request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return RoutstrResult{}, fmt.Errorf("Routstr request: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return RoutstrResult{}, fmt.Errorf("Routstr endpoint returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &completion); err != nil || len(completion.Choices) == 0 {
		return RoutstrResult{}, fmt.Errorf("Routstr endpoint returned no usable completion")
	}
	suggestions, err := sanitizeSuggestions(completion.Choices[0].Message.Content, count, req.Forbidden)
	if err != nil {
		return RoutstrResult{}, err
	}
	result := RoutstrResult{
		Suggestions:  suggestions,
		CostSats:     capSats,
		EstimateSats: capSats,
		BalanceSats:  balance,
		Source:       "routstr",
	}
	c.writeCache(result.Suggestions)
	return result, nil
}

func sanitizeSuggestions(content string, count int, forbidden []string) ([]Suggestion, error) {
	blocked := make(map[string]bool, len(forbidden))
	for _, f := range forbidden {
		blocked[strings.ToLower(strings.TrimSpace(f))] = true
	}
	seen := map[string]bool{}
	out := make([]Suggestion, 0, count)
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimLeft(line, "-*•0123456789. )\t")
		line = strings.Trim(line, "\"'` ")
		if line == "" {
			continue
		}
		if len(line) > MaxSSIDBytes {
			continue
		}
		// Keep only ordinary short names; reject sentences/commentary.
		if strings.ContainsAny(line, " \t,;:") {
			continue
		}
		key := strings.ToLower(line)
		if seen[key] || blocked[key] {
			continue
		}
		if err := ValidateGuestSSID(line, ""); err != nil {
			continue
		}
		seen[key] = true
		out = append(out, Suggestion{SSID: line, Source: "routstr"})
		if len(out) >= count {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("Routstr endpoint returned no valid SSID suggestions")
	}
	return out, nil
}

func (c *RoutstrConfig) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *RoutstrConfig) readCache(req RoutstrRequest) (RoutstrResult, bool) {
	if c.CachePath == "" {
		return RoutstrResult{}, false
	}
	raw, err := os.ReadFile(c.CachePath)
	if err != nil {
		return RoutstrResult{}, false
	}
	var cf cacheFile
	if err := json.Unmarshal(raw, &cf); err != nil {
		return RoutstrResult{}, false
	}
	ttl := c.CacheTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	if c.now().Sub(cf.CreatedAt) > ttl || c.now().Before(cf.CreatedAt.Add(-5*time.Minute)) {
		return RoutstrResult{}, false
	}
	blocked := map[string]bool{}
	for _, f := range req.Forbidden {
		blocked[strings.ToLower(strings.TrimSpace(f))] = true
	}
	out := make([]Suggestion, 0, len(cf.SSIDs))
	for _, s := range cf.SSIDs {
		if !blocked[strings.ToLower(strings.TrimSpace(s.SSID))] {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return RoutstrResult{}, false
	}
	count := req.Count
	if count <= 0 {
		count = 5
	}
	if len(out) > count {
		out = out[:count]
	}
	return RoutstrResult{Suggestions: out, Source: "routstr"}, true
}

func (c *RoutstrConfig) writeCache(suggestions []Suggestion) {
	if c.CachePath == "" || len(suggestions) == 0 {
		return
	}
	raw, err := json.Marshal(cacheFile{CreatedAt: c.now(), SSIDs: suggestions})
	if err != nil {
		return
	}
	// Cache is best effort; failure to persist must not lose suggestions that
	// were already paid for.
	_ = os.MkdirAll(filepath.Dir(c.CachePath), 0700)
	tmp := c.CachePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err == nil {
		_ = os.Rename(tmp, c.CachePath)
	}
}
