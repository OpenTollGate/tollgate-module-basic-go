package uplink

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func baseEnvelope(now time.Time) Envelope {
	return Envelope{
		SchemaVersion:    SchemaVersion,
		Source:           Source{Implementation: "test", Version: "0"},
		PathID:           "br-lan",
		BootID:           "boot-a",
		ConfigGeneration: 7,
		ObservedAt:       now.Add(-time.Second).Format(time.RFC3339),
		ValidForMS:       30_000,
		DeliveryState:    StateUp,
		CustomerPath: CustomerPath{
			EndpointClass: "public-http",
			AddressFamily: "ipv4",
			DNS:           StepResult{OK: true, TimeMS: 3},
			TCP:           StepResult{OK: true, TimeMS: 5},
			HTTP:          StepResult{OK: true, TimeMS: 9, Bytes: 512},
			Attempts:      1,
		},
	}
}

// --- freshness ---------------------------------------------------------

func TestFreshnessBoundary(t *testing.T) {
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	env := baseEnvelope(now)

	cases := []struct {
		name   string
		mutate func(*Envelope)
		at     time.Time
		want   FreshnessState
	}{
		{"just observed", func(*Envelope) {}, now, StateFresh},
		{"inside window", func(*Envelope) {}, now.Add(20 * time.Second), StateFresh},
		{"exactly at deadline", func(*Envelope) {}, now.Add(29 * time.Second), StateFresh},
		{"one ms past deadline", func(*Envelope) {}, now.Add(29*time.Second + time.Millisecond), StateStale},
		{"frozen file, clock moved on", func(*Envelope) {}, now.Add(5 * time.Minute), StateStale},
		{"zero validity", func(e *Envelope) { e.ValidForMS = 0 }, now, StateStale},
		{"negative validity", func(e *Envelope) { e.ValidForMS = -1 }, now, StateStale},
		{"missing observed_at", func(e *Envelope) { e.ObservedAt = "" }, now, StateStale},
		{"garbage observed_at", func(e *Envelope) { e.ObservedAt = "yesterday" }, now, StateStale},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := env
			tc.mutate(&e)
			got := e.Freshness(tc.at)
			if got.State != tc.want {
				t.Fatalf("state = %q want %q (reason %q)", got.State, tc.want, got.Reason)
			}
			if got.State == StateStale && got.Reason == "" {
				t.Fatal("stale freshness must carry a reason")
			}
		})
	}
}

func TestSameIdentityRejectsForeignBootOrConfig(t *testing.T) {
	env := baseEnvelope(time.Now())
	if !env.SameIdentity("boot-a", 7) {
		t.Fatal("own identity rejected")
	}
	if env.SameIdentity("boot-b", 7) {
		t.Fatal("evidence from a previous boot accepted after restart")
	}
	if env.SameIdentity("boot-a", 6) {
		t.Fatal("evidence from an older config generation accepted")
	}
	if env.SameIdentity("", 7) {
		t.Fatal("empty boot id matched")
	}
}

// --- derivation is monotone in ok, and blind to everything else ---------

func TestDeriveDeliveryStateIsMonotoneInOK(t *testing.T) {
	cases := []struct {
		name string
		cp   CustomerPath
		want DeliveryState
	}{
		{"no attempt at all", CustomerPath{}, StateUnknown},
		{"attempts but nothing ok", CustomerPath{Attempts: 1}, StateDown},
		{"http only", CustomerPath{Attempts: 1, HTTP: StepResult{OK: true}}, StateDegraded},
		{"dns+tcp", CustomerPath{Attempts: 1, DNS: StepResult{OK: true}, TCP: StepResult{OK: true}}, StateDegraded},
		{"all three", CustomerPath{Attempts: 1,
			DNS: StepResult{OK: true}, TCP: StepResult{OK: true}, HTTP: StepResult{OK: true}}, StateUp},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeriveDeliveryState(tc.cp); got != tc.want {
				t.Fatalf("state = %q want %q", got, tc.want)
			}
		})
	}
}

// The anti-substitution test: an envelope that carries healthy native
// diagnostics and no successful payload must not derive "up". If this ever
// passes with StateUp, the merge that this package exists to prevent has
// happened.
func TestNativeDiagnosticsCannotRaiseDeliveryState(t *testing.T) {
	yes := true
	cp := CustomerPath{
		EndpointClass: "public-http",
		AddressFamily: "ipv4",
		Attempts:      1,
		// link is up, carrier present, default route installed, and yet not a
		// single byte reached a destination from the customer path.
	}
	env := Envelope{
		SchemaVersion: SchemaVersion, PathID: "br-lan", BootID: "b",
		ObservedAt:   time.Now().Format(time.RFC3339),
		ValidForMS:   10_000,
		CustomerPath: cp,
		NativeDiagnostics: NativeDiagnostics{
			LinkUp: &yes, Carrier: &yes, DefaultRoute: &yes,
			Note: "wg handshake fine",
		},
		// A lying producer asserts up.
		DeliveryState: StateUp,
	}
	if got := DeriveDeliveryState(env.CustomerPath); got != StateDown {
		t.Fatalf("native diagnostics leaked into delivery: got %q want %q", got, StateDown)
	}
}

// --- policy fails closed -------------------------------------------------

type stubSource struct {
	env Envelope
	err error
}

func (s stubSource) Latest(context.Context) (Envelope, error) { return s.env, s.err }

func newTestPolicy(t *testing.T, src EvidenceSource, now time.Time) *Policy {
	t.Helper()
	p, err := NewPolicy(Policy{
		ExpectedPathID:           "br-lan",
		Source:                   src,
		Now:                      func() time.Time { return now },
		ExpectedBootID:           "boot-a",
		ExpectedConfigGeneration: 7,
		RequireEntitlement:       true,
		CheckEntitlement: func(_ context.Context, e Envelope, _ time.Time) error {
			// Synthetic authority for unit fixtures only; never used in production.
			if e.Entitlement == nil || e.Entitlement.Package != "1GB/1d" {
				return errors.New("unknown test entitlement")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	return p
}

func withEntitlement(e Envelope) Envelope {
	e.Entitlement = &Entitlement{Package: "1GB/1d", Bytes: 1_000_000_000}
	return e
}

func TestPolicyAllowsFreshEntitledCarryingPath(t *testing.T) {
	now := time.Now()
	env := withEntitlement(baseEnvelope(now))
	d := newTestPolicy(t, stubSource{env: env}, now).AllowSale(context.Background())
	if !d.Sell {
		t.Fatalf("expected sale allowed, got %+v", d)
	}
}

func TestPolicyRefusesEveryUnprovenCondition(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name    string
		src     EvidenceSource
		mutate  func(*Policy)
		wantWhy string
	}{
		{
			name:    "no evidence source result",
			src:     stubSource{err: errors.New("file missing")},
			wantWhy: "no evidence",
		},
		{
			name: "stale file with live process",
			src: stubSource{env: withEntitlement(func() Envelope {
				e := baseEnvelope(now.Add(-time.Hour))
				e.ObservedAt = now.Add(-time.Hour).Format(time.RFC3339)
				return e
			}())},
			wantWhy: "stale",
		},
		{
			name:    "evidence from a previous boot",
			src:     stubSource{env: withEntitlement(func() Envelope { e := baseEnvelope(now); e.BootID = "boot-old"; return e }())},
			wantWhy: "another boot",
		},
		{
			name:    "evidence from an older config generation",
			src:     stubSource{env: withEntitlement(func() Envelope { e := baseEnvelope(now); e.ConfigGeneration = 3; return e }())},
			wantWhy: "another boot",
		},
		{
			name: "path is down",
			src: stubSource{env: withEntitlement(func() Envelope {
				e := baseEnvelope(now)
				e.DeliveryState = StateDown
				e.CustomerPath = CustomerPath{Attempts: 1}
				return e
			}())},
			wantWhy: "down",
		},
		{
			name: "path is degraded",
			src: stubSource{env: withEntitlement(func() Envelope {
				e := baseEnvelope(now)
				e.DeliveryState = StateDegraded
				e.CustomerPath.HTTP = StepResult{}
				return e
			}())},
			wantWhy: "degraded",
		},
		{
			name: "path unknown",
			src: stubSource{env: withEntitlement(func() Envelope {
				e := baseEnvelope(now)
				e.DeliveryState = StateUnknown
				e.CustomerPath = CustomerPath{}
				return e
			}())},
			wantWhy: "unknown",
		},
		{
			name:    "no entitlement recorded",
			src:     stubSource{env: baseEnvelope(now)},
			wantWhy: "entitlement",
		},
		{
			name: "envelope lies about up",
			src: stubSource{env: withEntitlement(func() Envelope {
				e := baseEnvelope(now)
				e.DeliveryState = StateUp
				e.CustomerPath = CustomerPath{Attempts: 1} // nothing ok
				return e
			}())},
			wantWhy: "disagrees",
		},
		{
			name:    "wrong schema version",
			src:     stubSource{env: withEntitlement(func() Envelope { e := baseEnvelope(now); e.SchemaVersion = "2"; return e }())},
			wantWhy: "schema_version",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestPolicy(t, tc.src, now)
			if tc.mutate != nil {
				tc.mutate(p)
			}
			d := p.AllowSale(context.Background())
			if d.Sell {
				t.Fatalf("sale allowed when it must be refused (%s)", tc.name)
			}
			if !strings.Contains(d.Reason, tc.wantWhy) {
				t.Fatalf("reason %q does not mention %q", d.Reason, tc.wantWhy)
			}
		})
	}
}

// Zero-float bootstrap: a first-token sale may run without a purchased
// upstream package, but only when the operator opts out *explicitly*, and only
// while the path itself is fresh and carrying.
func TestPolicyBootstrapWindowStillRequiresCarryingPath(t *testing.T) {
	now := time.Now()
	p, err := NewPolicy(Policy{
		ExpectedPathID:           "br-lan",
		Source:                   stubSource{env: baseEnvelope(now)},
		Now:                      func() time.Time { return now },
		ExpectedBootID:           "boot-a",
		ExpectedConfigGeneration: 7,
		RequireEntitlement:       false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d := p.AllowSale(context.Background()); !d.Sell {
		t.Fatalf("bootstrap window should allow a first-token sale, got %+v", d)
	}

	broken := baseEnvelope(now)
	broken.CustomerPath = CustomerPath{Attempts: 1}
	broken.DeliveryState = StateDown
	p2, _ := NewPolicy(Policy{
		ExpectedPathID: "br-lan",
		Source:         stubSource{env: broken}, Now: func() time.Time { return now },
		ExpectedBootID: "boot-a", ExpectedConfigGeneration: 7,
		RequireEntitlement: false,
	})
	if d := p2.AllowSale(context.Background()); d.Sell {
		t.Fatal("bootstrap window must not sell over a down path")
	}
}

func TestNewPolicyRejectsNilSource(t *testing.T) {
	if _, err := NewPolicy(Policy{
		ExpectedPathID: "br-lan"}); !errors.Is(err, ErrNilSource) {
		t.Fatalf("err = %v want ErrNilSource", err)
	}
}

// --- the probe binds its source ------------------------------------------

// The binding is a property of the socket's origin, and the envelope records
// which origin was used. This test asserts exactly that and no more: the
// probe's observation is attributable to a named source address. It does NOT
// assert that a customer path is isolated from the router's uplink, because
// source binding cannot provide that — isolation is a routing property and is
// tested on the bench, not here. A test claiming otherwise would be decoration.
func TestProbeObservationIsAttributableToItsSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("payload-ok"))
	}))
	defer srv.Close()

	src := firstNonLoopbackIP(t)
	bound, err := SourceBoundDialer(src, 2*time.Second)
	if err != nil {
		t.Fatalf("SourceBoundDialer: %v", err)
	}
	if got := bound.Source().String(); got != src {
		t.Fatalf("dialer reports source %q want %q", got, src)
	}

	p, err := NewPathBoundProber(ProbeConfig{
		Dialer: bound, Timeout: 2 * time.Second, Attempts: 1,
		MaxBodyBytes: 64, ExpectBody: "payload-ok",
	})
	if err != nil {
		t.Fatal(err)
	}
	cp := p.Probe(context.Background(), Target{
		Class: "public-http", URL: srv.URL,
		Host: strings.TrimPrefix(srv.URL, "http://"), Family: "ipv4",
	})
	if !cp.HTTP.OK {
		t.Fatalf("expected a successful bounded fetch, got %+v", cp.HTTP)
	}
	if cp.HTTP.Bytes == 0 {
		t.Fatal("bytes were not recorded")
	}
	if got := DeriveDeliveryState(cp); got != StateUp {
		t.Fatalf("state = %q want up", got)
	}
}

// A 200 with an unexpected body is not delivery: captive portals and error
// pages answer 200. The byte count stays honest; the verdict is down.
func TestWrongBodyIsNotDelivery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("captive portal login"))
	}))
	defer srv.Close()

	bound, err := SourceBoundDialer(firstNonLoopbackIP(t), 2*time.Second)
	if err != nil {
		t.Skipf("no usable source address: %v", err)
	}
	p, err := NewPathBoundProber(ProbeConfig{
		Dialer: bound, Timeout: 2 * time.Second, Attempts: 1,
		MaxBodyBytes: 64, ExpectBody: "payload-ok",
	})
	if err != nil {
		t.Fatal(err)
	}
	cp := p.Probe(context.Background(), Target{
		Class: "public-http", URL: srv.URL,
		Host: strings.TrimPrefix(srv.URL, "http://"), Family: "ipv4",
	})
	if cp.HTTP.OK {
		t.Fatal("a 200 with the wrong body counted as delivery")
	}
	if cp.HTTP.Bytes == 0 {
		t.Fatal("bytes moved but were not recorded; the observation is not honest")
	}
	if got := DeriveDeliveryState(cp); got == StateUp {
		t.Fatalf("wrong-body response derived %q", got)
	}
}

// A redirect to a captive portal must not be followed and must not pass.
func TestRedirectIsNotDelivery(t *testing.T) {
	portal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("payload-ok"))
	}))
	defer portal.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, portal.URL, http.StatusFound)
	}))
	defer srv.Close()

	bound, err := SourceBoundDialer(firstNonLoopbackIP(t), 2*time.Second)
	if err != nil {
		t.Skipf("no usable source address: %v", err)
	}
	p, _ := NewPathBoundProber(ProbeConfig{
		Dialer: bound, Timeout: 2 * time.Second, Attempts: 1,
		MaxBodyBytes: 64, ExpectBody: "payload-ok",
	})
	cp := p.Probe(context.Background(), Target{
		Class: "public-http", URL: srv.URL,
		Host: strings.TrimPrefix(srv.URL, "http://"), Family: "ipv4",
	})
	if cp.HTTP.OK {
		t.Fatal("a 302 counted as delivery")
	}
}

// A black-holed path must cost bounded time, not hang a decision.
func TestProbeHonoursTimeout(t *testing.T) {
	// 203.0.113.0/24 is TEST-NET-3: reserved, never routed.
	bound, err := SourceBoundDialer(firstNonLoopbackIP(t), 200*time.Millisecond)
	if err != nil {
		t.Skipf("no usable source address: %v", err)
	}
	p, _ := NewPathBoundProber(ProbeConfig{
		Dialer: bound, Timeout: 200 * time.Millisecond, Attempts: 2,
		MaxBodyBytes: 64, ExpectBody: "x",
	})
	start := time.Now()
	cp := p.Probe(context.Background(), Target{
		Class: "public-http", URL: "http://203.0.113.7/", Host: "203.0.113.7:80", Family: "ipv4",
	})
	elapsed := time.Since(start)
	if elapsed > 3*time.Second {
		t.Fatalf("probe took %v; the ceiling did not hold", elapsed)
	}
	if cp.HTTP.OK {
		t.Fatal("reached a reserved address")
	}
	if cp.Attempts > 2 {
		t.Fatalf("attempts %d exceeded the configured ceiling", cp.Attempts)
	}
}

func TestProberRefusesUnboundDialer(t *testing.T) {
	if _, err := NewPathBoundProber(ProbeConfig{}); !errors.Is(err, ErrUnboundDialer) {
		t.Fatalf("err = %v want ErrUnboundDialer", err)
	}
}

func TestSourceBoundDialerRefusesAddressesThatCannotBeACustomer(t *testing.T) {
	for _, bad := range []string{"", "not-an-ip", "127.0.0.1", "::1", "0.0.0.0"} {
		if _, err := SourceBoundDialer(bad, time.Second); err == nil {
			t.Fatalf("accepted source %q", bad)
		}
	}
}

func firstNonLoopbackIP(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip("no interfaces")
	}
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok && !ipnet.IP.IsLoopback() && ipnet.IP.To4() != nil {
			return ipnet.IP.String()
		}
	}
	t.Skip("no non-loopback IPv4 address")
	return ""
}
