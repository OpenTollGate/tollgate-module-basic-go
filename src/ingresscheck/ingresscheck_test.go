package ingresscheck

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The address fixtures are deliberately split by reachability class, because
// every bug this package can have is a mis-classified address: a documentation
// range read as public would make every router look directly reachable.
const (
	publicV4     = "81.169.145.7"
	publicV4Alt  = "81.169.145.8"
	globalV6     = "2a00:1450:4001:80e::200e"
	globalV6Alt  = "2a00:1450:4001:80e::200f"
	sharedV4Addr = "100.64.12.7" // RFC 6598 carrier-grade NAT
	privateV4    = "192.168.1.5" // RFC 1918
	ulaV6        = "fd12:3456:789a::1"
	linkLocalV6  = "fe80::1"
)

func probeOK() *ProbeResult {
	return &ProbeResult{Completed: true, InboundOK: true, Reason: "the probe connected back"}
}

func probeFailed() *ProbeResult {
	return &ProbeResult{Completed: true, InboundOK: false, Reason: "connection timed out"}
}

func probeNotRun() *ProbeResult {
	return &ProbeResult{Completed: false, Reason: "the probe did not finish"}
}

func echo(v4, v6 string) *Echo { return &Echo{IPv4: v4, IPv6: v6} }

// TestClassifyStateTable is the state table: one case per documented state,
// plus the boundary cases that decide which state wins when two apply. The
// want/reachable pair is asserted together so a state that changes its
// reachability cannot hide behind the table.
func TestClassifyStateTable(t *testing.T) {
	cases := []struct {
		name      string
		in        Input
		want      State
		reachable bool
	}{
		{
			name: "no facts at all is unknown, not unverified",
			in:   Input{},
			want: StateUnknown,
		},
		{
			name: "global IPv6 with an agreeing echo and a completed successful probe is direct_v6",
			in:   Input{WAN6: []string{globalV6}, Echo: echo("", globalV6), Probe: probeOK()},
			want: StateDirectV6, reachable: true,
		},
		{
			name: "public IPv4 with an agreeing echo and a completed successful probe is direct_v4",
			in:   Input{WAN4: []string{publicV4}, Echo: echo(publicV4, ""), Probe: probeOK()},
			want: StateDirectV4, reachable: true,
		},
		{
			name: "IPv6 wins when both families are directly reachable",
			in: Input{
				WAN4: []string{publicV4}, WAN6: []string{globalV6},
				Echo: echo(publicV4, globalV6), Probe: probeOK(),
			},
			want: StateDirectV6, reachable: true,
		},
		{
			name: "a CIDR-spelled WAN address classifies like a bare one",
			in:   Input{WAN4: []string{publicV4 + "/24"}, Echo: echo(publicV4, ""), Probe: probeOK()},
			want: StateDirectV4, reachable: true,
		},
		{
			name: "a global address with no probe at all is unverified",
			in:   Input{WAN4: []string{publicV4}, Echo: echo(publicV4, "")},
			want: StateInboundUnverified,
		},
		{
			name: "a global address with no echo at all is unverified",
			in:   Input{WAN4: []string{publicV4}},
			want: StateInboundUnverified,
		},
		{
			name: "a global address with a probe that never completed is unverified",
			in:   Input{WAN4: []string{publicV4}, Echo: echo(publicV4, ""), Probe: probeNotRun()},
			want: StateInboundUnverified,
		},
		{
			name: "a public address whose echo disagrees with no probe is unverified",
			in:   Input{WAN4: []string{publicV4}, Echo: echo(publicV4Alt, "")},
			want: StateInboundUnverified,
		},
		{
			name: "a completed failing probe on a public address is inbound_blocked",
			in:   Input{WAN4: []string{publicV4}, Echo: echo(publicV4, ""), Probe: probeFailed()},
			want: StateInboundBlocked,
		},
		{
			name: "a completed failing probe on a global IPv6 address is inbound_blocked",
			in:   Input{WAN6: []string{globalV6}, Echo: echo("", globalV6), Probe: probeFailed()},
			want: StateInboundBlocked,
		},
		{
			name: "a completed failing probe with no echo is still inbound_blocked",
			in:   Input{WAN4: []string{publicV4}, Probe: probeFailed()},
			want: StateInboundBlocked,
		},
		{
			name: "RFC 6598 shared space is cgnat on its own",
			in:   Input{WAN4: []string{sharedV4Addr}},
			want: StateCGNAT,
		},
		{
			name: "RFC 6598 shared space with a differing echo is cgnat",
			in:   Input{WAN4: []string{sharedV4Addr}, Echo: echo(publicV4, "")},
			want: StateCGNAT,
		},
		{
			name: "a private WAN address with a differing echo is cgnat",
			in:   Input{WAN4: []string{privateV4}, Echo: echo(publicV4, "")},
			want: StateCGNAT,
		},
		{
			name: "a failing probe on a cgnat line is inbound_blocked, not masked by cgnat",
			in:   Input{WAN4: []string{sharedV4Addr}, Echo: echo(publicV4, ""), Probe: probeFailed()},
			want: StateInboundBlocked,
		},
		{
			name: "only a private IPv4 and no echo is no_global_address",
			in:   Input{WAN4: []string{privateV4}},
			want: StateNoGlobalAddress,
		},
		{
			name: "only a ULA is no_global_address",
			in:   Input{WAN6: []string{ulaV6}},
			want: StateNoGlobalAddress,
		},
		{
			name: "only a link-local IPv6 is no_global_address",
			in:   Input{WAN6: []string{linkLocalV6}},
			want: StateNoGlobalAddress,
		},
		{
			// A dual-stack CGNAT line (DS-Lite): the v4 side is NAT'd, but a
			// completed probe connected back over a native global IPv6. The v4
			// cgnat diagnosis must NOT veto a proven v6 reachability — the doc
			// promises direct_v6 for exactly these inputs.
			name: "private v4 with a contradicting echo, but a proven global v6 is direct_v6",
			in: Input{
				WAN4: []string{privateV4}, WAN6: []string{globalV6},
				Echo: echo(publicV4, globalV6), Probe: probeOK(),
			},
			want: StateDirectV6, reachable: true,
		},
		{
			name: "RFC 6598 v4 with a contradicting echo, but a proven global v6 is direct_v6",
			in: Input{
				WAN4: []string{sharedV4Addr}, WAN6: []string{globalV6},
				Echo: echo(publicV4, globalV6), Probe: probeOK(),
			},
			want: StateDirectV6, reachable: true,
		},
		{
			// The DS-Lite line with NO probe: the same addresses and echoes as
			// the direct_v6 cases above, but nothing has completed a probe, so
			// the v4 NAT diagnosis is the answer. This is the row that pins the
			// precedence in the other direction — a probe is what changes it.
			name: "dual-stack CGNAT with no probe at all is cgnat, not unverified",
			in: Input{
				WAN4: []string{privateV4}, WAN6: []string{globalV6},
				Echo: echo(publicV4, globalV6),
			},
			want: StateCGNAT,
		},
		{
			name: "dual-stack CGNAT with a probe that never completed is cgnat",
			in: Input{
				WAN4: []string{privateV4}, WAN6: []string{globalV6},
				Echo: echo(publicV4, globalV6), Probe: probeNotRun(),
			},
			want: StateCGNAT,
		},
		{
			name: "shared-space v4 with no global v6 is cgnat, not unverified",
			in: Input{
				WAN4: []string{sharedV4Addr}, WAN6: []string{ulaV6},
				Echo: echo(publicV4, ""), Probe: probeOK(),
			},
			want: StateCGNAT,
		},
		{
			name: "private v4 contradicted by the echo with no global v6 is cgnat",
			in: Input{
				WAN4: []string{privateV4}, WAN6: []string{ulaV6},
				Echo: echo(publicV4, ""), Probe: probeOK(),
			},
			want: StateCGNAT,
		},
		{
			name: "a private address the echo agrees with is no_global_address",
			in:   Input{WAN4: []string{privateV4}, Echo: echo(privateV4, "")},
			want: StateNoGlobalAddress,
		},
		{
			name: "a global IPv6 alongside a private IPv4 is judged on the global address",
			in:   Input{WAN4: []string{privateV4}, WAN6: []string{globalV6}, Echo: echo("", globalV6)},
			want: StateInboundUnverified,
		},
		{
			name: "a successful probe with no echo cannot name the reachable address",
			in:   Input{WAN4: []string{publicV4}, Probe: probeOK()},
			want: StateUnknown,
		},
		{
			name: "a successful probe with a disagreeing echo is unknown",
			in:   Input{WAN4: []string{publicV4}, Echo: echo(publicV4Alt, ""), Probe: probeOK()},
			want: StateUnknown,
		},
		{
			name: "an unparseable WAN address is not silently a public one",
			in:   Input{WAN4: []string{"not-an-address"}, Echo: echo(publicV4, ""), Probe: probeOK()},
			want: StateUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.in)
			if got.State != tc.want {
				t.Fatalf("Classify = %s (%s), want %s", got.State, got.Reason, tc.want)
			}
			if got.Reachable != tc.reachable {
				t.Fatalf("Reachable = %v, want %v (state %s)", got.Reachable, tc.reachable, got.State)
			}
			if strings.TrimSpace(got.Reason) == "" {
				t.Fatal("every verdict must carry a reason; an unexplained state cannot be acted on")
			}
		})
	}
}

// TestUnverifiedIsNotReachable is the card's hard rule stated as its own test:
// an address that no completed external probe has confirmed is NEVER a
// reachable verdict, however good the address looks.
func TestUnverifiedIsNotReachable(t *testing.T) {
	unverified := []struct {
		name string
		in   Input
	}{
		{"global IPv6, agreeing echo, no probe", Input{WAN6: []string{globalV6}, Echo: echo("", globalV6)}},
		{"public IPv4, agreeing echo, no probe", Input{WAN4: []string{publicV4}, Echo: echo(publicV4, "")}},
		{"public IPv4, no echo", Input{WAN4: []string{publicV4}}},
		{"probe supplied but never completed", Input{WAN4: []string{publicV4}, Echo: echo(publicV4, ""), Probe: probeNotRun()}},
		{"both families global, agreeing echoes, no probe", Input{
			WAN4: []string{publicV4}, WAN6: []string{globalV6}, Echo: echo(publicV4, globalV6),
		}},
	}
	for _, tc := range unverified {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.in)
			if got.Reachable {
				t.Fatalf("verdict %s reported reachable with no completed probe (%s)", got.State, got.Reason)
			}
			if got.State == StateDirectV4 || got.State == StateDirectV6 {
				t.Fatalf("verdict %s is a direct state with no completed probe", got.State)
			}
		})
	}
}

// TestBindAndForwardNeverProduceAReachableState pins the second half of the
// hard rule: the classifier may be handed a successful bind and a configured
// forward, and neither may move the verdict. The fields exist so this is an
// assertion rather than a convention.
func TestBindAndForwardNeverProduceAReachableState(t *testing.T) {
	base := Input{
		WAN4:  []string{publicV4},
		WAN6:  []string{globalV6},
		Echo:  echo(publicV4, globalV6),
		Probe: probeOK(),
	}
	plain := Classify(base)
	if !plain.Reachable {
		t.Fatalf("fixture must start from a reachable verdict, got %s (%s)", plain.State, plain.Reason)
	}

	for _, tc := range []struct {
		name string
		in   Input
	}{
		{"a successful bind alone", Input{WAN4: base.WAN4, WAN6: base.WAN6, Echo: base.Echo, BindSucceeded: true}},
		{"a configured forward alone", Input{WAN4: base.WAN4, WAN6: base.WAN6, Echo: base.Echo, ForwardConfigured: true}},
		{"a successful bind and a configured forward", Input{
			WAN4: base.WAN4, WAN6: base.WAN6, Echo: base.Echo,
			BindSucceeded: true, ForwardConfigured: true,
		}},
		{"a bind and a forward on a private address", Input{
			WAN4: []string{privateV4}, BindSucceeded: true, ForwardConfigured: true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.in)
			if got.Reachable {
				t.Fatalf("%s produced a reachable verdict (%s) with no completed probe", tc.name, got.State)
			}
		})
	}

	// And the reverse: adding the flags to an already-reachable verdict must
	// not change it, i.e. the fields are genuinely unread rather than merely
	// never sufficient.
	withFlags := base
	withFlags.BindSucceeded = true
	withFlags.ForwardConfigured = true
	if got := Classify(withFlags); got.State != plain.State || got.Reachable != plain.Reachable {
		t.Fatalf("the bind/forward flags changed a reachable verdict: %s -> %s", plain.State, got.State)
	}
}

// TestReachableStatesAreExactlyTheDirectOnes keeps the reachable set from
// growing silently: a new state added to the enum is not reachable until this
// test is edited on purpose.
func TestReachableStatesAreExactlyTheDirectOnes(t *testing.T) {
	all := []State{
		StateDirectV4, StateDirectV6, StateCGNAT, StateNoGlobalAddress,
		StateInboundUnverified, StateInboundBlocked, StateUnknown,
	}
	for _, s := range all {
		want := s == StateDirectV4 || s == StateDirectV6
		if got := s.Reachable(); got != want {
			t.Fatalf("State(%s).Reachable() = %v, want %v", s, got, want)
		}
	}
	if len(all) != 7 {
		t.Fatalf("the state enum has %d members; this test enumerates 7 — add the new state here", len(all))
	}
}

// TestVerdictJSONShape pins the wire shape the CLI and any sibling consumer
// read. State and reachable are always present: an omitted `reachable` field
// would read as false and hide a real verdict behind a zero value.
func TestVerdictJSONShape(t *testing.T) {
	data, err := json.Marshal(Classify(Input{WAN4: []string{publicV4}, Echo: echo(publicV4, ""), Probe: probeOK()}))
	if err != nil {
		t.Fatalf("marshal verdict: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal verdict: %v", err)
	}
	for _, key := range []string{"state", "reachable", "reason"} {
		if _, ok := parsed[key]; !ok {
			t.Errorf("verdict JSON is missing %q: %s", key, data)
		}
	}
	if parsed["state"] != string(StateDirectV4) {
		t.Errorf("state = %v, want %s", parsed["state"], StateDirectV4)
	}
	if parsed["reachable"] != true {
		t.Errorf("reachable = %v, want true", parsed["reachable"])
	}
}

// TestExternalStateIsAbsentByDefault: a router where nothing external has ever
// run must decode to "nothing was supplied", not to a zero-valued probe that
// reads as a completed failure.
func TestExternalStateIsAbsentByDefault(t *testing.T) {
	empty, err := ParseExternalState(nil)
	if err != nil {
		t.Fatalf("an empty record must be legal: %v", err)
	}
	if empty.Echo != nil || empty.Probe != nil {
		t.Fatalf("an empty record produced %+v", empty)
	}
	if got := Classify(empty.Input(Facts{WAN4: []string{publicV4}})); got.State != StateInboundUnverified {
		t.Fatalf("an empty record yielded %s, want %s", got.State, StateInboundUnverified)
	}

	full, err := ParseExternalState([]byte(`{
	  "echo": {"ipv4": "81.169.145.7"},
	  "probe": {"completed": true, "inbound_ok": true, "reason": "ok"}
	}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if full.Echo == nil || full.Echo.IPv4 != publicV4 {
		t.Fatalf("echo not parsed: %+v", full.Echo)
	}
	if full.Probe == nil || !full.Probe.Completed || !full.Probe.InboundOK {
		t.Fatalf("probe not parsed: %+v", full.Probe)
	}
	if got := Classify(full.Input(Facts{WAN4: []string{publicV4}})); got.State != StateDirectV4 {
		t.Fatalf("a completed successful probe with an agreeing echo yielded %s, want %s", got.State, StateDirectV4)
	}

	if _, err := ParseExternalState([]byte("{not json")); err == nil {
		t.Fatal("a malformed record must be refused, not read as absent")
	}
}

// TestCollectReadsOnlyTheWANInterfaces: the collector asks ubus about the two
// WAN interfaces and nothing else, and a failing call is reported rather than
// silently producing a router with no uplink.
func TestCollectReadsOnlyTheWANInterfaces(t *testing.T) {
	var called []string
	run := func(name string, args ...string) (string, error) {
		called = append(called, name+" "+strings.Join(args, " "))
		joined := strings.Join(args, " ")
		switch {
		// The wan6 test comes first: "network.interface.wan6" also contains
		// "wan", so a wan-first dispatch would answer the v6 read with the v4
		// payload and the fixture would never exercise the v6 path.
		case strings.Contains(joined, "."+WAN6Interface+" "):
			return `{"up":true,"ipv4-address":[],"ipv6-address":[{"address":"2a00:1450:4001:80e::200e","mask":64}]}`, nil
		case strings.Contains(joined, "."+WANInterface+" "):
			return `{"up":true,"ipv4-address":[{"address":"81.169.145.7","mask":24}],"ipv6-address":[]}`, nil
		}
		return "", nil
	}

	facts := Collect(run)
	if len(facts.WAN4) != 1 || facts.WAN4[0] != publicV4 {
		t.Fatalf("WAN4 = %v, want [%s]", facts.WAN4, publicV4)
	}
	if len(facts.WAN6) != 1 || facts.WAN6[0] != globalV6 {
		t.Fatalf("WAN6 = %v, want [%s]", facts.WAN6, globalV6)
	}
	if len(facts.Unreadable) != 0 {
		t.Fatalf("Unreadable = %v, want none", facts.Unreadable)
	}
	if len(called) != 2 {
		t.Fatalf("the collector ran %d commands (%v); it must ask exactly the two WAN interfaces", len(called), called)
	}
	for _, c := range called {
		if !strings.HasPrefix(c, "ubus ") {
			t.Fatalf("the collector ran %q; only ubus reads are allowed", c)
		}
		for _, verb := range []string{" set", " commit", " delete", " add", " restart", " reload"} {
			if strings.Contains(c, verb) {
				t.Fatalf("the collector ran %q, which is not a read", c)
			}
		}
	}
}

func TestCollectToleratesAnInterfaceThatDidNotAnswer(t *testing.T) {
	run := func(name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "."+WANInterface+" ") {
			return `{"up":false,"ipv4-address":[],"ipv6-address":[]}`, nil
		}
		return "", os.ErrNotExist
	}
	facts := Collect(run)
	if len(facts.Unreadable) != 1 || facts.Unreadable[0] != WAN6Interface {
		t.Fatalf("Unreadable = %v, want [%s]", facts.Unreadable, WAN6Interface)
	}
	if got := Classify(facts.Input(ExternalState{})); got.State != StateUnknown {
		t.Fatalf("a router with no readable uplink yielded %s, want %s", got.State, StateUnknown)
	}
}

func TestCollectWithoutARunnerDoesNotPanic(t *testing.T) {
	facts := Collect(nil)
	if len(facts.Unreadable) != 2 {
		t.Fatalf("Unreadable = %v, want both interfaces named", facts.Unreadable)
	}
}

func TestCollectIgnoresUnparseableUbusOutput(t *testing.T) {
	run := func(name string, args ...string) (string, error) { return "<html>login</html>", nil }
	facts := Collect(run)
	if len(facts.WAN4) != 0 || len(facts.WAN6) != 0 {
		t.Fatalf("unparseable ubus output produced addresses: %+v", facts)
	}
	if len(facts.Unreadable) != 2 {
		t.Fatalf("Unreadable = %v, want both interfaces named", facts.Unreadable)
	}
}

// TestPackageImportsNothingThatCanWriteOrListen is the structural fence,
// modelled on src/updatecheck. Diagnosis must be unable to write, spawn a
// process or open a listener: the import set is checked, so a later patch that
// "just" applies the forward fails a test instead of shipping.
func TestPackageImportsNothingThatCanWriteOrListen(t *testing.T) {
	forbidden := map[string]string{
		"os":                    "filesystem writes, removal and directory creation live behind os",
		"io/ioutil":             "file writes",
		"os/exec":               "running a process (nft, uci commit, service reload)",
		"syscall":               "raw syscalls, including bind and kill",
		"os/signal":             "process control",
		"net":                   "opening a listener or dialing out — use net/netip for addresses only",
		"database/sql":          "persistence",
		"golang.org/x/sys/unix": "raw syscalls",
	}
	for _, finding := range fenceFindings(".", forbidden) {
		t.Error(finding)
	}

	// Prove the fence can fail, against a real Go source file that compiles.
	// A fence that has never gone RED is decoration: this plants an os import
	// in a scratch directory and requires the check to report a refusal. The
	// planted file is scanned directly, not through t.Run — a deliberately
	// failing subtest would also fail this parent test, which is not the point.
	dir := t.TempDir()
	planted := filepath.Join(dir, "planted.go")
	body := "package planted\n\nimport \"os\"\n\nfunc f() string { return os.Getenv(\"HOME\") }\n"
	if err := os.WriteFile(planted, []byte(body), 0o600); err != nil {
		t.Fatalf("write the planted source: %v", err)
	}
	findings := fenceFindings(dir, forbidden)
	if len(findings) == 0 {
		t.Fatal("the fence accepted a source file importing os: it is decorative")
	}
	found := false
	for _, f := range findings {
		if strings.Contains(f, `"os"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the planted os import was not named in the findings: %v", findings)
	}
}

// fenceFindings scans one directory's non-test Go sources for anything that
// can write, spawn a process or open a listener, and returns one finding per
// violation. It is a free function rather than inline in the test so the test
// can also run it against a planted file and require a non-empty answer: a
// fence that has never refused anything is decoration.
func fenceFindings(dir string, forbidden map[string]string) []string {
	var findings []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		return append(findings, fmt.Sprintf("read package dir: %v", err))
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			findings = append(findings, fmt.Sprintf("read %s: %v", name, err))
			continue
		}
		body := string(src)
		for pkg, why := range forbidden {
			if strings.Contains(body, `"`+pkg+`"`) {
				findings = append(findings, fmt.Sprintf("%s imports %q: %s — ingress diagnosis must stay read-only", name, pkg, why))
			}
		}
		for _, ident := range []string{
			"WriteFile", "os.Create(", "MkdirAll", "os.Remove", "exec.Command",
			"net.Listen", "net.Dial", "iptables", "nft ", "uci set", "uci commit",
		} {
			if strings.Contains(body, ident) {
				findings = append(findings, fmt.Sprintf("%s uses %q: ingress diagnosis must not write, run a process or listen", name, ident))
			}
		}
	}
	if checked == 0 {
		findings = append(findings, "no non-test source files found; the fence checked nothing")
	}
	return findings
}

// TestDocumentationAndBenchmarkAddressesAreNotPublic pins the address classes
// Go's netip does NOT cover: RFC 5737 documentation space and RFC 2544
// benchmark space are global unicast by every stdlib test, so a naive
// "global unicast and not private" predicate would call them publishable.
func TestDocumentationAndBenchmarkAddressesAreNotPublic(t *testing.T) {
	for _, raw := range []string{
		"192.0.2.1", "198.51.100.7", "203.0.113.9", // RFC 5737
		"198.18.0.5", "198.19.255.254", // RFC 2544 benchmarking
	} {
		addr := netip.MustParseAddr(raw)
		if isPublicV4(addr) {
			t.Errorf("%s isPublicV4 = true; documentation/benchmark space is not publishable", raw)
		}
		if got := Classify(Input{WAN4: []string{raw}}); got.State != StateNoGlobalAddress {
			t.Errorf("%s classified as %s, want %s", raw, got.State, StateNoGlobalAddress)
		}
	}
	if isGlobalV6(netip.MustParseAddr("2001:db8::1")) {
		t.Error("2001:db8::1 isGlobalV6 = true; RFC 3849 documentation space is not publishable")
	}
	if got := Classify(Input{WAN6: []string{"2001:db8::1"}}); got.State != StateNoGlobalAddress {
		t.Errorf("2001:db8::1 classified as %s, want %s", got.State, StateNoGlobalAddress)
	}

	// The neighbours must still be publishable, or the guard passes by
	// excluding everything.
	for _, raw := range []string{publicV4, "100.63.1.1", "198.17.255.254", "198.20.0.1"} {
		if !isPublicV4(netip.MustParseAddr(raw)) {
			t.Errorf("%s isPublicV4 = false; this address is outside the excluded ranges", raw)
		}
	}
	if !isGlobalV6(netip.MustParseAddr(globalV6)) {
		t.Errorf("%s isGlobalV6 = false; a real global address must stay publishable", globalV6)
	}
}

// TestEveryAddressClassReasonNamesTheReadAddress guards the reason text: a
// verdict whose reason does not name what was read cannot be acted on.
func TestEveryAddressClassReasonNamesTheReadAddress(t *testing.T) {
	for _, in := range []Input{
		{WAN4: []string{sharedV4Addr}},
		{WAN4: []string{privateV4}},
		{WAN4: []string{privateV4}, Echo: echo(publicV4, "")},
	} {
		got := Classify(in)
		want := in.WAN4[0]
		if !strings.Contains(got.Reason, want) {
			t.Errorf("Classify(%v) reason %q does not name the address read (%s)", in.WAN4, got.Reason, want)
		}
		if got.State != StateCGNAT && got.State != StateNoGlobalAddress {
			t.Errorf("Classify(%v) = %s; private/shared space is never publishable", in.WAN4, got.State)
		}
	}
	if testing.Verbose() {
		fmt.Println("address-class reasons checked")
	}
}
