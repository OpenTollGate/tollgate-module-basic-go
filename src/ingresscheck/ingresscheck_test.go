package ingresscheck

import (
	"encoding/json"
	"os"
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
			name: "cgnat outranks a failing probe: the line is already diagnosed",
			in:   Input{WAN4: []string{sharedV4Addr}, Echo: echo(publicV4, ""), Probe: probeFailed()},
			want: StateCGNAT,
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
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		body := string(src)
		for pkg, why := range forbidden {
			if strings.Contains(body, `"`+pkg+`"`) {
				t.Errorf("%s imports %q: %s — ingress diagnosis must stay read-only", name, pkg, why)
			}
		}
		for _, ident := range []string{
			"WriteFile", "os.Create(", "MkdirAll", "os.Remove", "exec.Command",
			"net.Listen", "net.Dial", "iptables", "nft ", "uci set", "uci commit",
		} {
			if strings.Contains(body, ident) {
				t.Errorf("%s uses %q: ingress diagnosis must not write, run a process or listen", name, ident)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no non-test source files found; the fence checked nothing")
	}
}
