package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
)

// The loop's whole job is to turn a measurement into a gate decision. These
// tests drive it against a real HTTP server so the probe path (status, size,
// content) is exercised rather than stubbed.

func TestProbeLoopAllowsWhenThePathCarries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("PAYLOAD-OK-0123456789"))
	}))
	defer srv.Close()

	g := uplink.NewGate(time.Now)
	probe := uplink.ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 5, ExpectBody: "PAYLOAD-OK"}
	required := uplink.Required{uplink.ProbeEvidenceName}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runProbeLoopEvery(ctx, g, probe, required, 100*time.Millisecond, 300*time.Millisecond)

	// The first probe runs immediately.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if allowed, _ := g.MaySell(); allowed {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	allowed, reason := g.MaySell()
	t.Fatalf("loop never allowed a carrying path: allowed=%v reason=%q", allowed, reason)
}

// A captive portal answering 200 with a large body must not pass: the body is
// substituted, and the probe is content-checked precisely for this.
func TestProbeLoopRefusesSubstitutedOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("please log in to continue using this network"))
	}))
	defer srv.Close()

	g := uplink.NewGate(time.Now)
	probe := uplink.ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 5, ExpectBody: "PAYLOAD-OK"}
	required := uplink.Required{uplink.ProbeEvidenceName}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runProbeLoopEvery(ctx, g, probe, required, 100*time.Millisecond, 300*time.Millisecond)

	// Give it long enough to have run at least one probe.
	time.Sleep(500 * time.Millisecond)
	if allowed, _ := g.MaySell(); allowed {
		t.Fatal("loop allowed a portal page that answered 200 with a large body")
	}
}

// A path that dies must remove the ability to sell, not linger on the last
// good measurement forever.
func TestProbeLoopRevokesWhenThePathDies(t *testing.T) {
	var broken atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken.Load() {
			// Answer, but with nothing the probe accepts.
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Write([]byte("PAYLOAD-OK-0123456789"))
	}))

	g := uplink.NewGate(time.Now)
	probe := uplink.ProbeConfig{ProbeURL: srv.URL, ExpectBytes: 5, ExpectBody: "PAYLOAD-OK"}
	required := uplink.Required{uplink.ProbeEvidenceName}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runProbeLoopEvery(ctx, g, probe, required, 100*time.Millisecond, 300*time.Millisecond)

	waitAllowed := func(want bool) bool {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if allowed, _ := g.MaySell(); allowed == want {
				return true
			}
			time.Sleep(20 * time.Millisecond)
		}
		return false
	}

	if !waitAllowed(true) {
		t.Fatal("loop never allowed a carrying path")
	}
	broken.Store(true)
	// The next measurement must revoke. probeInterval is 30s, so this asserts
	// the loop re-measures rather than trusting the first result forever; the
	// test allows for the evidence's own validity window as well.
	if !waitAllowed(false) {
		t.Fatal("loop kept allowing after the path started failing")
	}
	srv.Close()
}

// A nil gate must not panic: the loop is started from wiring that may decide
// not to install one.
func TestProbeLoopNilGateIsSafe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runProbeLoop(ctx, nil, uplink.ProbeConfig{}, nil) // must return without panicking
}

func TestProbeConfigured(t *testing.T) {
	if probeConfigured(uplink.ProbeConfig{}) {
		t.Fatal("an empty probe reported itself configured")
	}
	if !probeConfigured(uplink.ProbeConfig{ProbeURL: "http://x/"}) {
		t.Fatal("a probe with a URL reported itself unconfigured")
	}
}
