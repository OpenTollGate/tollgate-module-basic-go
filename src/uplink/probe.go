package uplink

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// ProbeConfig describes what to measure. The zero value measures nothing, so
// a caller that forgets to configure probes gets no evidence rather than a
// false green.
type ProbeConfig struct {
	// ProbeURL is fetched through the path under test. It must return 200.
	ProbeURL string
	// ExpectBytes is the minimum payload that must arrive. A probe that
	// returns a short body is a failure, not a success.
	ExpectBytes int64
	// ExpectBody, when set, must appear in the first bytes of the response.
	// Size alone does not prove the request reached the intended origin: a
	// captive portal or an intercepting proxy can answer 200 with a large
	// body. Empty means no content check, which is only safe for a probe
	// whose origin cannot be substituted.
	ExpectBody string
	// RequireBound makes Dial mandatory. With no dialer the probe is
	// unknown rather than measured on the default route, because the default
	// route is not the path being sold.
	RequireBound bool
	// Timeout bounds the entire probe. Zero means the default.
	Timeout time.Duration
	// Dial, when set, selects the path (for example a bound interface or a
	// source address). Nil dials normally, which is only correct when this
	// process's own routing already sends traffic down the path being sold.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Now is injectable for tests. Nil means time.Now.
	Now func() time.Time
}

// Result is the outcome of one probe run, already shaped as Evidence.
func (c ProbeConfig) run(ctx context.Context) Evidence {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	e := Evidence{
		Source:     "probe",
		Name:       ProbeEvidenceName,
		Measured:   true,
		ObservedAt: now().UTC(),
		// A probe result is only usable for as long as another probe would
		// have replaced it: two probe intervals. The caller sets this
		// explicitly through ValidForMS after the run.
		ValidForMS: int64(3 * timeout / time.Millisecond),
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if strings.TrimSpace(c.ProbeURL) == "" {
		e.Outcome = OutcomeUnknown
		e.Detail = "no probe URL configured"
		return e
	}
	if c.RequireBound && c.Dial == nil {
		e.Outcome = OutcomeUnknown
		e.Detail = "probe unbound: path binding is required and no dialer is set"
		return e
	}

	tr := &http.Transport{
		// A probe must not be answered by a cache or a captive portal.
		Proxy:                 nil,
		DisableCompression:    true,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: timeout,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if c.Dial != nil {
				return c.Dial(ctx, network, addr)
			}
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// A redirect is a different endpoint; measuring it would
			// measure something else.
			return errors.New("probe: redirect refused")
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ProbeURL, nil)
	if err != nil {
		e.Outcome = OutcomeUnknown
		e.Detail = "probe request unbuildable"
		return e
	}
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("User-Agent", "tollgate-uplink-probe/1")
	start := now()
	resp, err := client.Do(req)
	if err != nil {
		e.Outcome = OutcomeNoPath
		e.Detail = redact(err.Error())
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		e.Outcome = OutcomeDegraded
		e.Detail = fmt.Sprintf("status %d", resp.StatusCode)
		return e
	}
	// Read a bounded amount, but count what actually arrived.
	limit := c.ExpectBytes
	if limit <= 0 {
		limit = 1
	}
	limit += 4096 // allow the server's own padding without unbounded reads
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	n := int64(len(body))
	e.Bytes = n
	e.LatencyMS = int(now().Sub(start) / time.Millisecond)
	if err != nil && !errors.Is(err, io.EOF) {
		e.Outcome = OutcomeDegraded
		e.Detail = redact(err.Error())
		return e
	}
	if n < c.ExpectBytes {
		// The classic failure: something answered, little crossed.
		e.Outcome = OutcomeDegraded
		e.Detail = fmt.Sprintf("short body: %d of %d bytes", n, c.ExpectBytes)
		return e
	}
	if c.ExpectBody != "" && !bytes.Contains(body, []byte(c.ExpectBody)) {
		// A substitute origin answered. Size proves bytes crossed something,
		// not that they crossed the path we sell.
		e.Outcome = OutcomeDegraded
		e.Detail = "response did not carry the expected marker"
		return e
	}
	e.Outcome = OutcomeCarrying
	return e
}

// redact strips anything that could carry a credential from an error string.
// net/http embeds the request URL in some errors, and a probe URL is operator
// supplied, so userinfo must not reach a log or a status file.
func redact(s string) string {
	if at := strings.IndexByte(s, '@'); at >= 0 {
		// Drop everything between the scheme separator and the '@'.
		start := 0
		if i := strings.Index(s, "://"); i >= 0 {
			start = i + 3
		}
		if start < at {
			s = s[:start] + "redacted@" + s[at+1:]
		}
	}
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}

// Run executes one probe and returns its evidence. It never returns an error:
// a probe that could not run is evidence of unknown delivery, which is a
// deny, not an exception the caller might swallow.
func (c ProbeConfig) Run(ctx context.Context) Evidence { return c.run(ctx) }
