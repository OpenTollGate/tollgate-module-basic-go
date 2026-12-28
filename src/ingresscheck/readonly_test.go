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
func TestPackageImportsNothingThatCanWriteOrListen(t *testing.T) {
	forbiddenImports := map[string]string{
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
	}

	// "net" is allowed, but ONLY for the pure address-parsing functions:
	// net.ParseIP and friends classify an address without touching a socket.
	// Everything else in net — resolving, dialing, listening, enumerating
	// interfaces — is refused by name on the resolved selector, so an import
	// alias cannot hide it.
	allowedNetFuncs := map[string]bool{
		"ParseIP":   true,
		"ParseCIDR": true,
		"IPv4":      true,
		"IPv6":      true,
		"IP":        true,
		"CIDR":      true,
		// Constants, not entry points: IPv6len is just the number 16.
		"IPv6len": true,
		"IPv4len": true,
	}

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

			// 1. Forbidden imports, by resolved path. go/parser keeps the path
			// and the alias separately, so `import n "os/exec"` is caught here.
			for _, imp := range file.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if why, bad := forbiddenImports[path]; bad {
					t.Errorf("%s imports %q: %s — ingress diagnosis must stay read-only", name, path, why)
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
							t.Errorf("%s uses net.%s at line %d: only the pure address-parsing functions are allowed here (resolving, dialing, listening and interface enumeration are refused)",
								name, sel.Sel.Name, fset.Position(sel.Pos()).Line)
						}
						return true
					}
				}
				// A method call on a non-import receiver: this is the
				// net.DefaultResolver.LookupIPAddr shape. Refuse the dangerous
				// METHOD NAMES regardless of how the receiver was spelled.
				if isDangerousSelectorName(sel.Sel.Name) {
					t.Errorf("%s calls .%s(...) at line %d: ingress diagnosis must not resolve, dial, listen or run processes, whatever the receiver is called",
						name, sel.Sel.Name, fset.Position(sel.Pos()).Line)
				}
				return true
			})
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

// TestNonRoutableRangesAreNotGlobal pins the ranges that can never be reached
// from the public internet even though they are not RFC 1918 private. The
// documentation ranges matter most: a fixture or a lab router can genuinely
// hold 203.0.113.x, and reporting "you have a global address" for one is
// exactly the silent-wrong answer this package exists to avoid.
func TestNonRoutableRangesAreNotGlobal(t *testing.T) {
	nonGlobal := []string{
		"192.0.2.5",           // TEST-NET-1 (documentation)
		"198.51.100.7",        // TEST-NET-2 (documentation)
		"203.0.113.9",         // TEST-NET-3 (documentation)
		"2001:db8::1",         // documentation v6 (2001:db8::/32)
		"192.0.0.1",           // IETF protocol assignments
		"192.88.99.1",         // 6to4 relay anycast (deprecated)
		"100.64.3.9",          // RFC 6598 carrier-grade NAT
		"10.0.0.1",            // RFC 1918
		"172.16.0.1",          // RFC 1918
		"192.168.1.1",         // RFC 1918
		"fd00::1",             // ULA
		"fe80::1",             // link-local
		"127.0.0.1",           // loopback
		"169.254.10.1",        // link-local v4
		"0.0.0.0",             // unspecified
		"0.1.2.3",             // 0.0.0.0/8 — "this network", never routable
		"0.0.0.1",             // 0.0.0.0/8
		"::1.2.3.4",           // deprecated IPv4-compatible form (IANA reserved)
		"64:ff9b::1.2.3.4",    // NAT64 well-known prefix, not publicly routable
		"64:ff9b:1::c0a8:101", // RFC 8215 local-use NAT64
		"2002:c0a8:0101::1",   // 6to4 wrapping 192.168.1.1 — carries no traffic
		"224.0.0.1",           // multicast
		"::ffff:203.0.113.9",  // v4-mapped form of a documentation range
		"::ffff:192.168.1.1",  // v4-mapped form of a private range
		"::ffff:0.1.2.3",      // v4-mapped form of 0.0.0.0/8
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
