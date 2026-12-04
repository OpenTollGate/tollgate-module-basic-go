package uplink

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A captive portal or an intercepting proxy can answer 200 with a large body.
// Without an expected-content check, size alone is not evidence the upstream
// routed the request.
func TestProbeRejectsUnexpectedContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("portal", 2000)))
	}))
	defer srv.Close()

	e := ProbeConfig{
		ProbeURL:    srv.URL,
		ExpectBytes: 64,
		ExpectBody:  "TOLLGATE-PROBE-OK",
		Timeout:     5 * time.Second,
	}.Run(context.Background())
	if e.Outcome == OutcomeCarrying {
		t.Fatalf("body without the expected marker read as carrying: %+v", e)
	}
}

func TestProbeAcceptsExpectedContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("TOLLGATE-PROBE-OK " + strings.Repeat("x", 4096)))
	}))
	defer srv.Close()

	e := ProbeConfig{
		ProbeURL:    srv.URL,
		ExpectBytes: 64,
		ExpectBody:  "TOLLGATE-PROBE-OK",
		Timeout:     5 * time.Second,
	}.Run(context.Background())
	if e.Outcome != OutcomeCarrying {
		t.Fatalf("expected content rejected: %+v", e)
	}
}

// Truncated or oversized bodies must not be read as carrying.
func TestProbeRejectsNon2xx(t *testing.T) {
	for _, code := range []int{http.StatusNoContent, http.StatusFound, http.StatusInternalServerError} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
		}))
		e := ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 16, Timeout: 5 * time.Second}.Run(context.Background())
		srv.Close()
		if e.Outcome == OutcomeCarrying {
			t.Fatalf("status %d read as carrying", code)
		}
	}
}

// Path binding: when the caller requires a bound dialer and supplies none, the
// probe must not measure the router's default route and call it the sold path.
func TestProbeUnboundIsUnknownWhenBindingRequired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
	}))
	defer srv.Close()

	e := ProbeConfig{
		ProbeURL:     srv.URL,
		ExpectBytes:  16,
		RequireBound: true,
		Timeout:      5 * time.Second,
	}.Run(context.Background())
	if e.Outcome == OutcomeCarrying {
		t.Fatalf("unbound probe claimed carrying: %+v", e)
	}
	if e.Outcome != OutcomeUnknown {
		t.Fatalf("outcome = %q, want unknown", e.Outcome)
	}
	if !strings.Contains(e.Detail, "unbound") {
		t.Fatalf("detail does not say why: %q", e.Detail)
	}
}

func TestProbeBoundDialerIsUsed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
	}))
	defer srv.Close()
	used := 0
	e := ProbeConfig{
		ProbeURL:     srv.URL,
		ExpectBytes:  16,
		RequireBound: true,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			used++
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		Timeout: 5 * time.Second,
	}.Run(context.Background())
	if used == 0 {
		t.Fatal("bound dialer never used")
	}
	if e.Outcome != OutcomeCarrying {
		t.Fatalf("bound probe failed: %+v", e)
	}
}
