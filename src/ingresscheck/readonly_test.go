package ingresscheck

import (
	"os"
	"strings"
	"testing"
)

// The same structural promise src/updatecheck makes: this package decides
// whether the router is publicly reachable, and it must not be able to make it
// so. A future edit that imports net/http, os/exec, syscall or calls
// net.Listen fails here — the guarantee is the import list, not reviewer
// diligence. Mirrors updatecheck's TestPackageImportsNothingThatCanWriteOrReload.
func TestPackageImportsNothingThatCanWriteOrListen(t *testing.T) {
	forbidden := map[string]string{
		"os":                    "filesystem writes and file removal",
		"io/ioutil":             "file writes",
		"os/exec":               "running a process (nft, uci, service reload)",
		"syscall":               "raw syscalls, including exec and kill",
		"os/signal":             "process control",
		"path/filepath":         "filesystem path manipulation for writes",
		"database/sql":          "persistence",
		"golang.org/x/sys/unix": "raw syscalls",
		"net/http":              "speaking HTTP to the network — a diagnostic must not open connections",
		"net/http/httptest":     "starting an HTTP server",
		"plugin":                "loading arbitrary code at runtime",
		"unsafe":                "raw memory access that can defeat the fence itself",
		"embed":                 "compiling file contents into the binary",
	}
	// net itself IS allowed, because net.ParseIP is how addresses are
	// classified; the DNS and interface entry points are not, and the
	// identifier check below is what enforces that.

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
			"WriteFile", "os.Create(", "MkdirAll", "os.Remove",
			"exec.Command", "net.Listen", "http.Get", "http.Post",
			"http.ListenAndServe", "net.Dial", "syscall.",
			// net.LookupIP/LookupHost/Resolve* perform DNS queries — a network
			// operation, and the one that would let a "diagnostic" phone home.
			"net.LookupIP", "net.LookupHost", "net.LookupAddr",
			"net.LookupCNAME", "net.LookupTXT", "net.LookupMX",
			"net.ResolveIPAddr", "net.ResolveUDPAddr", "net.ResolveTCPAddr",
			"net.DialUDP", "net.DialTCP", "net.DialTimeout", "net.DialContext",
			"net.InterfaceAddrs", "net.Interfaces",
		} {
			if strings.Contains(body, ident) {
				t.Errorf("%s uses %q: ingress diagnosis must not write files, run processes, dial, resolve or listen", name, ident)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no non-test source files found; the fence checked nothing")
	}
}

// TestNonRoutableRangesAreNotGlobal pins the ranges that can never be reached
// from the public internet even though they are not RFC 1918 private. The
// documentation ranges matter most: a fixture or a lab router can genuinely
// hold 203.0.113.x, and reporting "you have a global address" for one is
// exactly the silent-wrong answer this package exists to avoid.
func TestNonRoutableRangesAreNotGlobal(t *testing.T) {
	nonGlobal := []string{
		"192.0.2.5",          // TEST-NET-1 (documentation)
		"198.51.100.7",       // TEST-NET-2 (documentation)
		"203.0.113.9",        // TEST-NET-3 (documentation)
		"2001:db8::1",        // documentation v6 (2001:db8::/32)
		"192.0.0.1",          // IETF protocol assignments
		"192.88.99.1",        // 6to4 relay anycast (deprecated)
		"100.64.3.9",         // RFC 6598 carrier-grade NAT
		"10.0.0.1",           // RFC 1918
		"172.16.0.1",         // RFC 1918
		"192.168.1.1",        // RFC 1918
		"fd00::1",            // ULA
		"fe80::1",            // link-local
		"127.0.0.1",          // loopback
		"169.254.10.1",       // link-local v4
		"0.0.0.0",            // unspecified
		"224.0.0.1",          // multicast
		"::ffff:203.0.113.9", // v4-mapped form of a documentation range
		"::ffff:192.168.1.1", // v4-mapped form of a private range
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
