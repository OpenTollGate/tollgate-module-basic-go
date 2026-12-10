package updatecheck

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// The safety claim of this package is structural, so it is asserted
// structurally. updatecheck is the detection half of the update programme: it
// may READ one feed over HTTPS and report. It may not write, reload, install,
// or listen. A reviewer should not have to take that on trust, and a future
// patch that quietly adds an install step must fail here rather than in a
// code review nobody re-read.
//
// The fence is a whitelist over the package's own imports. If a change needs a
// capability that is not on the list, the right answer is a new package with
// its own review, not a wider allowlist — edit the allowlist only alongside
// that decision record.
var allowedImports = map[string]bool{
	"context":      true,
	"encoding/xml": true,
	"errors":       true,
	"fmt":          true,
	"io":           true,
	"net/http":     true,
	"net/url":      true,
	"sort":         true,
	"strconv":      true,
	"strings":      true,
	"sync":         true,
	"time":         true,
}

// Identifiers that would mean the package grew a side effect. They are matched
// against the parsed source of every non-test file.
var forbiddenTokens = []string{
	"os.WriteFile", "os.OpenFile", "os.Create", "os.Remove", "os.RemoveAll",
	"os.Mkdir", "os.Rename", "os.Chmod",
	"exec.Command", "exec.CommandContext",
	"net.Listen", "http.ListenAndServe", "http.ListenAndServeTLS",
	"syscall.", "/etc/tollgate", "ubus", "uci ",
}

func TestPackageImportsNothingThatCanWriteOrListen(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("%s does not parse: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if !allowedImports[path] {
				t.Errorf("%s imports %q, which is not on the read-only allowlist", name, path)
			}
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, tok := range forbiddenTokens {
			if strings.Contains(string(src), tok) {
				t.Errorf("%s contains %q — updatecheck must not write, reload, or listen", name, tok)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no non-test Go files were inspected; the fence would pass vacuously")
	}
}

// A behavioural counterpart: one forced check performs exactly one request and
// leaves no listener of its own behind. The httptest server is the ONLY socket
// in this test, and it counts every connection it sees.
func TestOneCheckIsExactlyOneRequest(t *testing.T) {
	body, err := os.ReadFile("testdata/packages-releases.atom")
	if err != nil {
		t.Fatal(err)
	}
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	c := NewChecker(Options{
		Installed: "v0.6.0-rc4",
		Channel:   func() string { return ChannelStable },
		Fetch: func(ctx context.Context, channel string) (Release, error) {
			f := NewFetcher(srv.Client())
			f.URL = srv.URL
			return f.Fetch(ctx, channel)
		},
	})
	st := c.Check(context.Background())
	if st.State != StateOK || !st.UpdateAvailable {
		t.Fatalf("fixture check = %s/%v: %s", st.State, st.UpdateAvailable, st.Reason)
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("one check must be exactly one request, saw %d", got)
	}
	// Status() is served from memory: it must not add a request.
	_ = c.Status()
	_ = c.Status()
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("cached reads must not hit the network, saw %d requests", got)
	}

	// The response the daemon exposes carries no credential and no seed.
	if st.Latest == nil || strings.Contains(strings.ToLower(st.Latest.Version), "secret") {
		t.Fatalf("unexpected latest payload: %+v", st.Latest)
	}
}

// The AST fence above is the guard; this asserts the guard actually fails when
// the package grows a write. It is a self-test of the fence, not of production
// code: a temporary file is scanned with the same rules.
func TestFenceRejectsAWrite(t *testing.T) {
	src := `package updatecheck
import "os"
func mutate() { _ = os.WriteFile("/etc/tollgate/config.json", nil, 0o644) }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "planted.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	rejected := false
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if !allowedImports[path] {
			rejected = true
		}
	}
	for _, tok := range forbiddenTokens {
		if strings.Contains(src, tok) {
			rejected = true
		}
	}
	if !rejected {
		t.Fatal("the fence accepted a file that writes to /etc/tollgate")
	}
	var _ ast.Node = f
}
