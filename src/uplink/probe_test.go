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

// A probe must count bytes that actually crossed, not merely a 200.
func TestProbeRequiresPayload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A captive portal shape: 200 with a tiny body.
		_, _ = w.Write([]byte("<html>login</html>"))
	}))
	defer srv.Close()

	e := ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 4096, Timeout: 5 * time.Second}.Run(context.Background())
	if e.Outcome != OutcomeDegraded {
		t.Fatalf("short body accepted: %+v", e)
	}
	if e.Bytes >= 4096 {
		t.Fatalf("byte count wrong: %d", e.Bytes)
	}
	if !e.Measured || e.Source != "probe" {
		t.Fatalf("probe evidence mislabelled: %+v", e)
	}
}

func TestProbeCarryingWhenPayloadArrives(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, 8192))
	}))
	defer srv.Close()

	e := ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 4096, Timeout: 5 * time.Second}.Run(context.Background())
	if e.Outcome != OutcomeCarrying {
		t.Fatalf("expected carrying, got %+v", e)
	}
	if e.Bytes < 4096 {
		t.Fatalf("expected at least 4096 bytes, got %d", e.Bytes)
	}
	if e.ValidForMS <= 0 {
		t.Fatalf("probe evidence never expires: %+v", e)
	}
}

func TestProbeRejectsNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(make([]byte, 8192))
	}))
	defer srv.Close()

	e := ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 16, Timeout: 5 * time.Second}.Run(context.Background())
	if e.Outcome != OutcomeDegraded {
		t.Fatalf("non-200 accepted: %+v", e)
	}
}

// A redirect is a different endpoint; following it would measure something
// other than the path under test.
func TestProbeRefusesRedirect(t *testing.T) {
	var reached bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			reached = true
			_, _ = w.Write(make([]byte, 8192))
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()

	e := ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 16, Timeout: 5 * time.Second}.Run(context.Background())
	if reached {
		t.Fatal("probe followed a redirect")
	}
	if e.Outcome != OutcomeNoPath {
		t.Fatalf("expected no-path on redirect refusal, got %+v", e)
	}
}

func TestProbeNoURLIsUnknownNotCarrying(t *testing.T) {
	e := ProbeConfig{ExpectBytes: 16}.Run(context.Background())
	if e.Outcome != OutcomeUnknown {
		t.Fatalf("unconfigured probe claimed %q", e.Outcome)
	}
}

// A closed port must be a path failure, never an exception the caller drops.
func TestProbeClosedPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	e := ProbeConfig{ProbeURL: "http://" + addr, ExpectBytes: 16, Timeout: 3 * time.Second}.Run(context.Background())
	if e.Outcome != OutcomeNoPath {
		t.Fatalf("closed port reported %q", e.Outcome)
	}
}

func TestProbeRedactsUserinfo(t *testing.T) {
	got := redact("Get \"http://user:hunter2@example.invalid/x\": dial fail")
	if strings.Contains(got, "hunter2") || strings.Contains(got, "user:") {
		t.Fatalf("credential survived redaction: %q", got)
	}
	if !strings.Contains(got, "redacted@example.invalid") {
		t.Fatalf("redaction lost the host: %q", got)
	}
}

func TestProbeTruncatesLongErrors(t *testing.T) {
	got := redact(strings.Repeat("x", 1000))
	if len(got) > 250 {
		t.Fatalf("long error not truncated: %d bytes", len(got))
	}
}

// A probe that never completes must return unknown/no-path rather than hanging
// past its timeout.
func TestProbeHonoursTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()

	start := time.Now()
	e := ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 16, Timeout: 200 * time.Millisecond}.Run(context.Background())
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("probe overran its timeout: %v", elapsed)
	}
	if e.Outcome == OutcomeCarrying {
		t.Fatalf("timed-out probe claimed carrying: %+v", e)
	}
}
