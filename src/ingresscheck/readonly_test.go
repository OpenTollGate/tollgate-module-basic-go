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
	}
	// net itself IS allowed, because net.ParseIP is how addresses are
	// classified; the listening and dialing entry points are not, and the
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
		} {
			if strings.Contains(body, ident) {
				t.Errorf("%s uses %q: ingress diagnosis must not write files, run processes, dial or listen", name, ident)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no non-test source files found; the fence checked nothing")
	}
}

// A status must serialise with the three fields a consumer needs and no
// accidental extras (no wallet data, no config echo).
func TestStatusJSONShape(t *testing.T) {
	s := Diagnose(Observation{WANIPv4: "203.0.113.7", EchoIPv4: "203.0.113.7"})
	if s.State != StateInboundUnverified {
		t.Fatalf("fixture state = %q", s.State)
	}
	for _, field := range []string{"state", "reason", "reachable"} {
		if !strings.Contains(mustJSON(t, s), `"`+field+`"`) {
			t.Errorf("Status JSON missing %q: %s", field, mustJSON(t, s))
		}
	}
}
