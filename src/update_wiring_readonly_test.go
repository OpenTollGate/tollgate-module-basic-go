package main

// The daemon-side read-only fence, scoped to the update wiring.
//
// src/update_readonly_test.go covers the parts of the update path that live in
// their own files (update_adapter.go, updatecheck/). The function that actually
// wires the checker into the running daemon lives in main.go, a file that
// legitimately writes, execs and listens all over the place — so a file-wide
// scan is useless there. The first version of this test scanned main.go whole
// and went red on ten unrelated calls (net.Listen at the API bind, exec.Command
// in the upstream detector, os.ReadFile of the lease table). This version walks
// the syntax tree and refuses a forbidden call only INSIDE startUpdateChecker,
// which is where a careless "let me cache the answer in /etc/tollgate" would be
// added.
//
// It is anchored, not merely permissive: the function must exist, must
// construct a checker, and must be called from somewhere in main.go. Renaming
// or emptying the wiring therefore fails the fence instead of vacuously passing
// it.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// forbiddenUpdateCallSuffixes are matched against "<import path>.<selector>",
// so an aliased import cannot smuggle a writer past the fence.
var forbiddenUpdateCallSuffixes = []string{
	"os.WriteFile",
	"os.Create",
	"os.OpenFile",
	"os.Remove",
	"os.RemoveAll",
	"os.Rename",
	"os.Mkdir",
	"os.MkdirAll",
	"os.Chmod",
	"os.Chown",
	"os.Symlink",
	"os.Truncate",
	"os/exec.Command",
	"os/exec.CommandContext",
	"net.Listen",
	"net.ListenPacket",
	"net.ListenTCP",
	"net.ListenUDP",
	"net/http.ListenAndServe",
	"net/http.ListenAndServeTLS",
	"net/http.Serve",
	"net/http.ServeTLS",
}

// callNamePatterns catches the service-control and config-write verbs by NAME,
// because those live in this repo's own packages and in the ubus/uci wrappers
// where an import-path list would be a moving target.
var callNamePatterns = regexp.MustCompile(`(?i)^(reload|restart|restartservice|reloadservice|saveconfig|setconfig|writeconfig|ubuscall)$`)

func TestDaemonUpdateWiringWritesNothing(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}

	imports := map[string]string{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatalf("unquote import %s: %v", spec.Path.Value, err)
		}
		name := path
		if i := lastSlash(path); i >= 0 {
			name = path[i+1:]
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = path
	}

	var wiring *ast.FuncDecl
	calledFromMain := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "startUpdateChecker" {
				calledFromMain++
			}
		}
		return true
	})
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "startUpdateChecker" {
			continue
		}
		wiring = fn
		break
	}
	if wiring == nil {
		t.Fatalf("main.go no longer declares startUpdateChecker: the read-only fence has lost its anchor (rename it here too, do not delete the fence)")
	}
	if wiring.Body == nil {
		t.Fatalf("startUpdateChecker has no body: the fence cannot inspect a declaration")
	}
	if calledFromMain == 0 {
		t.Fatalf("startUpdateChecker is declared but never called: the wiring (and this fence) is dead code")
	}

	// The anchor must still be the real wiring, otherwise a stub would satisfy
	// the scan while the actual check moved somewhere unwatched.
	var constructsChecker, startsChecker bool
	var violations []string

	ast.Inspect(wiring.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			switch fun := node.Fun.(type) {
			case *ast.SelectorExpr:
				id, ok := fun.X.(*ast.Ident)
				if !ok {
					break
				}
				full := imports[id.Name] + "." + fun.Sel.Name
				for _, forbidden := range forbiddenUpdateCallSuffixes {
					if full == forbidden {
						violations = append(violations, fmt.Sprintf("%s at %s", full, fset.Position(node.Pos())))
					}
				}
				if callNamePatterns.MatchString(fun.Sel.Name) {
					violations = append(violations, fmt.Sprintf("%s at %s (service control / config write)", full, fset.Position(node.Pos())))
				}
				if fun.Sel.Name == "NewChecker" && id.Name == "updatecheck" {
					constructsChecker = true
				}
				if fun.Sel.Name == "Start" {
					startsChecker = true
				}
			}
		case *ast.BasicLit:
			if node.Kind != token.STRING {
				break
			}
			value, err := strconv.Unquote(node.Value)
			if err != nil {
				break
			}
			for _, forbidden := range []string{"/etc/tollgate", "/etc/init.d", "/etc/config"} {
				if strings.Contains(value, forbidden) {
					violations = append(violations, fmt.Sprintf("literal %q at %s", value, fset.Position(node.Pos())))
				}
			}
		}
		return true
	})

	if !constructsChecker || !startsChecker {
		t.Fatalf("startUpdateChecker no longer constructs and starts an updatecheck.Checker (constructs=%v starts=%v): re-anchor this fence at the new wiring", constructsChecker, startsChecker)
	}

	sort.Strings(violations)
	if len(violations) != 0 {
		t.Fatalf("the update wiring in main.go is no longer read-only:\n  %s", strings.Join(violations, "\n  "))
	}
}

func lastSlash(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}
