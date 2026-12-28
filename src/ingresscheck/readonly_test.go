package ingresscheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strconv"
	"strings"
	"testing"
)

// The structural promise: this package decides whether the router is publicly
// reachable, and it must not be able to make it so. The guarantee is the code
// itself, not reviewer diligence.
//
// This check parses the package's own non-test sources with go/parser and works
// from RESOLVED import paths and selector expressions, rather than
// string-matching source text. That distinction is not cosmetic: an earlier
// version of this fence matched identifiers, and review defeated it twice —
// `import n "net"; n.Dial(...)` slipped past every identifier check, and
// `net.DefaultResolver.LookupIPAddr(ctx, host)`, a plain and idiomatic DNS
// query, was never in any identifier list. A fence that a one-word import alias
// defeats is decoration.
//
// The remaining limits are inherent to any static check (a selector assembled at
// run time, or reached through reflection) and are the same limits
// src/updatecheck's mirror carries.
// forbiddenImports are refused outright, by resolved import path.
var forbiddenImports = map[string]string{
	"os":                    "filesystem writes and file removal",
	"io/ioutil":             "file writes",
	"os/exec":               "running a process (nft, uci, service reload)",
	"syscall":               "raw syscalls, including exec and kill",
	"os/signal":             "process control",
	"path/filepath":         "filesystem path manipulation for writes",
	"database/sql":          "persistence",
	"golang.org/x/sys/unix": "raw syscalls",
	"net/http":              "speaking HTTP to the network",
	"net/http/httptest":     "starting an HTTP server",
	"net/rpc":               "RPC over the network",
	"plugin":                "loading arbitrary code at runtime",
	"unsafe":                "raw memory access that can defeat this fence itself",
	"embed":                 "compiling file contents into the binary",
	"log":                   "log.Fatal calls os.Exit, which ends the process — a diagnostic must not be able to terminate its caller",
	"log/slog":              "the same process-exit path through a different logger",
}

// allowedNetFuncs is the ONLY part of "net" this package may use: the pure
// address-parsing functions, which classify an address without touching a
// socket. Everything else in net — resolving, dialing, listening, enumerating
// interfaces — is refused by name on the resolved selector, so an import alias
// cannot hide it. The constants are here because IPv6len is just the number 16.
var allowedNetFuncs = map[string]bool{
	"ParseIP":   true,
	"ParseCIDR": true,
	"IPv4":      true,
	"IPv6":      true,
	"IP":        true,
	"CIDR":      true,
	"IPv6len":   true,
	"IPv4len":   true,
}

// fenceViolations is the SINGLE implementation of the read-only rules. Both the
// real-tree check and the planted-drift harness call it, which is the point: a
// harness with its own copy of the rules tests the copy, not the fence — the
// first version of TestFenceHasAVerdict did exactly that and stayed green while
// the real dot-import rule was deleted.
func fenceViolations(fset *token.FileSet, filename string, file *ast.File) []string {
	var out []string

	// 1. Forbidden imports, by resolved path. go/parser keeps the path and the
	// alias separately, so `import n "os/exec"` is caught here.
	//
	// A DOT-IMPORT is refused outright, whatever the path. Dot-importing net
	// makes its names bare identifiers (`LookupHost(h)`), which are not
	// SelectorExprs and so are invisible to the selector walk below — a
	// compiling change that defeated this fence completely until a review
	// demonstrated it. Nothing in this package needs one, so the honest rule is:
	// no dots.
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if imp.Name != nil && imp.Name.Name == "." {
			out = append(out, filename+" dot-imports \""+path+"\": a dot-import hides the imported names from the selector walk, so it cannot be audited — import the package normally")
			continue
		}
		if why, bad := forbiddenImports[path]; bad {
			out = append(out, filename+" imports \""+path+"\": "+why+" — ingress diagnosis must stay read-only")
		}
	}

	// 2. Selector expressions, with their import resolved to a path.
	aliases := map[string]string{}
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		alias := path
		if i := strings.LastIndex(path, "/"); i >= 0 {
			alias = path[i+1:]
		}
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		aliases[alias] = path
	}
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if ident, ok := sel.X.(*ast.Ident); ok {
			if pkgPath, isImport := aliases[ident.Name]; isImport {
				if pkgPath == "net" && !allowedNetFuncs[sel.Sel.Name] {
					out = append(out, filename+" uses net."+sel.Sel.Name+" at line "+itoa(fset.Position(sel.Pos()).Line)+": only the pure address-parsing functions are allowed here (resolving, dialing, listening and interface enumeration are refused)")
				}
				return true
			}
		}
		// A method call on a non-import receiver: this is the
		// net.DefaultResolver.LookupIPAddr shape. Refuse the dangerous METHOD
		// NAMES regardless of how the receiver was spelled.
		if isDangerousSelectorName(sel.Sel.Name) {
			out = append(out, filename+" calls ."+sel.Sel.Name+"() at line "+itoa(fset.Position(sel.Pos()).Line)+": ingress diagnosis must not resolve, dial, listen or run processes, whatever the receiver is called")
		}
		return true
	})
	return out
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestPackageImportsNothingThatCanWriteOrListen(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool {
		n := fi.Name()
		return strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go")
	}, 0)
	if err != nil {
		t.Fatalf("parse package: %v", err)
	}
	checked := 0
	for _, pkg := range pkgs {
		for name, file := range pkg.Files {
			checked++
			for _, v := range fenceViolations(fset, name, file) {
				t.Error(v)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no non-test source files found; the fence checked nothing")
	}
}

// isDangerousSelectorName is the belt to the import-resolution braces: the
// method and function NAMES that mean "talk to the network or the filesystem",
// refused wherever they appear. This is what closes the
// net.DefaultResolver.LookupIPAddr hole, which no import-path check can see.
func isDangerousSelectorName(name string) bool {
	switch name {
	case "LookupIP", "LookupIPAddr", "LookupHost", "LookupAddr", "LookupCNAME",
		"LookupTXT", "LookupMX", "LookupNS", "LookupSRV", "LookupPort",
		"Dial", "DialTimeout", "DialContext", "DialUDP", "DialTCP", "DialIP",
		"Listen", "ListenUDP", "ListenTCP", "ListenIP", "ListenPacket",
		"ResolveIPAddr", "ResolveUDPAddr", "ResolveTCPAddr",
		"InterfaceAddrs", "Interfaces", "InterfaceByIndex", "InterfaceByName",
		"Command", "CommandContext", "StartProcess", "OpenFile", "WriteFile",
		"Remove", "RemoveAll", "MkdirAll", "Mkdir", "Exit":
		return true
	}
	return false
}

// TestFenceHasAVerdict is the planted-drift harness: a fence that cannot fail is
// decoration (AGENTS.md §4). Each planted source is fed to the same logic the
// fence uses and MUST be refused. If someone weakens the fence — by deleting a
// forbidden import, the dot-import rule, or a dangerous selector name — this
// test reddens even though the real tree is still clean.
func TestFenceHasAVerdict(t *testing.T) {
	planted := []struct {
		name string
		src  string
	}{
		{"plain os/exec", `package p
import "os/exec"
func f() { _ = exec.Command("nft") }`},
		{"aliased os/exec", `package p
import e "os/exec"
func f() { _ = e.Command("nft") }`},
		{"dot-imported net", `package p
import . "net"
func f(h string) { _, _ = LookupHost(h) }`},
		{"aliased net dial", `package p
import n "net"
func f() { _, _ = n.Dial("tcp", "x:1") }`},
		{"resolver method value", `package p
import "net"
func f(ctx context.Context) { _, _ = net.DefaultResolver.LookupIPAddr(ctx, "x") }`},
		{"plain net.Listen", `package p
import "net"
func f() { _, _ = net.Listen("tcp", ":80") }`},
		{"net/http", `package p
import "net/http"
func f() { _, _ = http.Get("http://x") }`},
		{"net.LookupIP", `package p
import "net"
func f() { _, _ = net.LookupIP("x") }`},
		// The belt's exclusive territory. The receiver here is a locally
		// declared type, NOT an import, so no import-path rule can see it and
		// only isDangerousSelectorName can refuse it. Without these three the
		// belt was unexercised: deleting "Dial", "LookupIPAddr" or "Command"
		// from it left this harness green, because every other net case is
		// already caught by the import braces.
		{"belt-only: local type with Dial", `package p
type conn struct{}
func (conn) Dial(network, addr string) (int, error) { return 0, nil }
func f(c conn) { _, _ = c.Dial("tcp", "x:1") }`},
		{"belt-only: local type with LookupIPAddr", `package p
type r struct{}
func (r) LookupIPAddr(ctx int, host string) (int, error) { return 0, nil }
func f(x r) { _, _ = x.LookupIPAddr(1, "x") }`},
		{"belt-only: local type with Command", `package p
type runner struct{}
func (runner) Command(name string) int { return 0 }
func f(x runner) { _ = x.Command("nft") }`},
		// The import rule's exclusive territory: a function from a forbidden
		// package whose NAME the belt does not carry, so only the resolved
		// import path can refuse it.
		{"import-rule-only: os/exec.LookPath", `package p
import "os/exec"
func f() { _, _ = exec.LookPath("nft") }`},
		{"process-exit via log.Fatal", `package p
import "log"
func f() { log.Fatal("bye") }`},
	}

	for _, tc := range planted {
		t.Run(tc.name, func(t *testing.T) {
			if !fenceRefuses(t, tc.src) {
				t.Errorf("the fence ACCEPTED planted source %q — it can no longer fail, so it guards nothing", tc.name)
			}
		})
	}
}

// fenceRefuses runs the fence's own decision logic over one source string and
// reports whether it was refused. It calls the SAME fenceViolations the real
// check uses — the earlier version duplicated the rules and therefore tested
// the duplicate.
func fenceRefuses(t *testing.T, src string) bool {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "planted.go", src, 0)
	if err != nil {
		t.Fatalf("planted source does not parse (fix the fixture, not the fence): %v", err)
	}
	return len(fenceViolations(fset, "planted.go", file)) > 0
}

// TestPrefixBoundariesAreExact pins the EDGES of each non-routable IPv6 prefix,
// in both directions. The earlier fixtures only tested the first address of
// each range, which is why a /28 check written as a /32 check survived five
// review rounds: 2001:10::1 was correctly rejected while 2001:1f::1 was
// reported reachable. A prefix test that only probes its own start proves
// nothing about its width.
func TestPrefixBoundariesAreExact(t *testing.T) {
	// last address INSIDE each prefix — must not be global
	inside := []string{
		"2001:0:ffff:ffff:ffff:ffff:ffff:ffff",    // end of 2001::/32 Teredo
		"2001:2:0:ffff:ffff:ffff:ffff:ffff",       // end of 2001:2::/48 benchmarking
		"2001:1f:ffff:ffff:ffff:ffff:ffff:ffff",   // end of 2001:10::/28 ORCHID
		"2001:2f:ffff:ffff:ffff:ffff:ffff:ffff",   // end of 2001:20::/28 ORCHIDv2
		"3fff:0fff:ffff:ffff:ffff:ffff:ffff:ffff", // end of 3fff::/20 documentation
	}
	for _, ip := range inside {
		if isGlobal(ip) {
			t.Errorf("isGlobal(%q) = true, but this is the last address inside a non-routable prefix", ip)
		}
	}

	// first address OUTSIDE each prefix — must be global, because wrongly
	// rejecting a routable address is the mirror-image defect
	outside := []string{
		"2001:1::1",    // just past 2001::/32 Teredo
		"2001:2:1::1",  // just past 2001:2::/48 benchmarking (but inside 2001:2::/32)
		"2001:30::1",   // just past 2001:20::/28 ORCHIDv2
		"3fff:1000::1", // just past 3fff::/20 documentation
		"2001:4860::1", // a genuinely routable address, for contrast
	}
	for _, ip := range outside {
		if !isGlobal(ip) {
			t.Errorf("isGlobal(%q) = false, but this address is outside every non-routable prefix", ip)
		}
	}

	// the 2001:2::/48 case deserves its own assertion: the /32 that contains
	// it is NOT wholly non-routable, and treating it as if it were rejected
	// real addresses.
	if isGlobal("2001:2:1::1") == isGlobal("2001:2::1") {
		t.Errorf("2001:2::/48 benchmarking was applied as a /32: 2001:2::1 and 2001:2:1::1 are judged identically")
	}
}

// TestNonRoutableRangesAreNotGlobal pins the ranges that can never be reached
// from the public internet even though they are not RFC 1918 private. The
// documentation ranges matter most: a fixture or a lab router can genuinely
// hold 203.0.113.x, and reporting "you have a global address" for one is
// exactly the silent-wrong answer this package exists to avoid.
func TestNonRoutableRangesAreNotGlobal(t *testing.T) {
	nonGlobal := []string{
		"192.0.2.5",                          // TEST-NET-1 (documentation)
		"198.51.100.7",                       // TEST-NET-2 (documentation)
		"203.0.113.9",                        // TEST-NET-3 (documentation)
		"2001:db8::1",                        // documentation v6 (2001:db8::/32)
		"192.0.0.8",                          // 192.0.0.0/24 except the two anycasts
		"192.0.0.0",                          // 192.0.0.0/29 — correctly non-global
		"192.88.99.1",                        // 6to4 relay anycast (deprecated)
		"100.64.3.9",                         // RFC 6598 carrier-grade NAT
		"10.0.0.1",                           // RFC 1918
		"172.16.0.1",                         // RFC 1918
		"192.168.1.1",                        // RFC 1918
		"fd00::1",                            // ULA
		"fe80::1",                            // link-local
		"127.0.0.1",                          // loopback
		"169.254.10.1",                       // link-local v4
		"0.0.0.0",                            // unspecified
		"0.1.2.3",                            // 0.0.0.0/8 — "this network", never routable
		"0.0.0.1",                            // 0.0.0.0/8
		"::1.2.3.4",                          // deprecated IPv4-compatible form (IANA reserved)
		"64:ff9b::1.2.3.4",                   // NAT64 well-known prefix, not publicly routable
		"64:ff9b:1::c0a8:101",                // RFC 8215 local-use NAT64
		"2002:c0a8:0101::1",                  // 6to4 wrapping 192.168.1.1 — carries no traffic
		"100::abcd:1234:abcd:1234",           // 100::/64 discard-only (RFC 6666)
		"2001::1",                            // 2001::/32 Teredo — encodes a host behind IPv4 NAT
		"2001:0:4136:e378:8000:63:eeef:7dad", // Teredo, full form
		"::ffff:0:1.2.3.4",                   // ::ffff:0:0/96 IPv4-translated; To4() is nil here
		"5f00::1",                            // unallocated — IsGlobalUnicast is true, nothing routes it
		"3fff::1",                            // RFC 9637 IPv6 documentation prefix (3fff::/20)
		"3fff:0fff:ffff::1",                  // still inside 3fff::/20
		"2001:2::1",                          // 2001:2::/48 benchmarking
		"2001:10::1",                         // 2001:10::/28 ORCHID (deprecated)
		"2001:20::1",                         // 2001:20::/28 ORCHIDv2
		"224.0.0.1",                          // multicast
		"::ffff:203.0.113.9",                 // v4-mapped form of a documentation range
		"::ffff:192.168.1.1",                 // v4-mapped form of a private range
		"::ffff:0.1.2.3",                     // v4-mapped form of 0.0.0.0/8
	}
	for _, ip := range nonGlobal {
		if isGlobal(ip) {
			t.Errorf("isGlobal(%q) = true, but this address can never be reached from the internet", ip)
		}
	}

	global := []string{
		"8.8.8.8",
		"1.1.1.1",
		"2606:4700:4700::1111",
		"2001:4860:4860::8888",
		// 192.0.0.9/32 (PCP anycast) and 192.0.0.10/32 (TURN anycast) are the
		// two exceptions inside 192.0.0.0/24: IANA lists both as globally
		// reachable. They are never a plausible WAN address, which is exactly
		// why they need a fixture — without one, reinstating the blanket /24
		// rule leaves the suite green, and a rule that cannot fail is
		// decoration.
		"192.0.0.9",
		"192.0.0.10",
	}
	for _, ip := range global {
		if !isGlobal(ip) {
			t.Errorf("isGlobal(%q) = false, but this is a routable public address", ip)
		}
	}
}

// A v4-mapped address must be judged by its IPv4 meaning, not by its 16-byte
// spelling. net.IP keeps a mapped address as 16 bytes, and Go's predicates
// answer differently for the mapped and the 4-byte form, so a carrier-grade or
// documentation address hidden in a mapped form would otherwise be reported as
// globally reachable.
func TestMappedAddressesUseTheirIPv4Meaning(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"::ffff:203.0.113.9", false}, // mapped documentation range
		{"::ffff:100.64.3.9", false},  // mapped carrier-grade NAT
		{"::ffff:192.168.1.1", false}, // mapped private range
		{"::ffff:8.8.8.8", true},      // mapped genuine public address
	}
	for _, c := range cases {
		if got := isGlobal(c.ip); got != c.want {
			t.Errorf("isGlobal(%q) = %v, want %v — a mapped address must be judged by its IPv4 meaning", c.ip, got, c.want)
		}
	}
}

// And the whole classification, not just the predicate: a mapped CGNAT address
// reported by an external observer must still produce a CGNAT verdict rather
// than falling through to a direct state.
func TestMappedEchoStillDetectsCGNAT(t *testing.T) {
	got := Diagnose(Observation{WANIPv4: "192.168.1.2", EchoIPv4: "::ffff:8.8.8.8"})
	if got.State != StateCGNAT {
		t.Fatalf("state = %q (%s), want cgnat: a mapped public echo still means the router is behind upstream NAT", got.State, got.Reason)
	}
	if got.Reachable {
		t.Fatal("a CGNAT verdict must never be reachable")
	}
}

func TestStatusJSONShape(t *testing.T) {
	s := Diagnose(Observation{WANIPv4: "93.184.216.34", EchoIPv4: "93.184.216.34"})
	if s.State != StateInboundUnverified {
		t.Fatalf("fixture state = %q", s.State)
	}
	for _, field := range []string{"state", "reason", "reachable"} {
		if !strings.Contains(mustJSON(t, s), `"`+field+`"`) {
			t.Errorf("Status JSON missing %q: %s", field, mustJSON(t, s))
		}
	}
}
