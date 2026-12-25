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
// WHAT THIS FENCE IS, AND IS NOT. It is a tripwire against a DIRECT edit of the
// wiring: a call written there by hand is caught. It is not a proof of
// read-onlyness, because a syntactic scan cannot follow an indirect write.
// Known and accepted holes, each of which the tripwire misses:
//   - a write reached through a helper declared elsewhere in package main;
//   - a function value (`f := os.WriteFile; f(...)`);
//   - a path assembled by concatenation, which no single string literal holds;
//   - a package-level var whose value was computed in another function.
// The package-level fence in src/updatecheck (import-set based) and the
// behaviour fence in src/update_readonly_test.go (a full cycle compared
// byte-for-byte) are what cover those; this test exists so that the wiring
// itself cannot drift away from the shape they prove.
//
// It is anchored, not merely permissive: the function must exist, must assign
// the result of updatecheck.NewChecker to a variable, must start THAT variable,
// and must be called somewhere in main.go. Renaming, stubbing or orphaning the
// wiring fails the fence instead of vacuously passing it.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// forbiddenUpdateCalls are matched exactly against "<import path>.<selector>",
// so an aliased import cannot smuggle a writer past the fence.
var forbiddenUpdateCalls = []string{
	"os.WriteFile",
	"os.Create",
	"os.CreateTemp",
	"os.OpenFile",
	"os.NewFile",
	"os.Remove",
	"os.RemoveAll",
	"os.Rename",
	"os.Link",
	"os.Mkdir",
	"os.MkdirAll",
	"os.MkdirTemp",
	"os.Chmod",
	"os.Chown",
	"os.Symlink",
	"os.Truncate",
	"io/ioutil.WriteFile",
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

// writeVerbPrefixes catches this repo's own writers by NAME, because they live
// in packages where an exact-path list would be a moving target and because a
// future config_manager helper will be named after what it does. It is a
// prefix match, not a regexp alternation, so SaveIdentities, SaveInstallConfig,
// InstallConfig.Save and ReloadConfig are all inside it.
var writeVerbPrefixes = []string{
	"save", "write", "persist", "flush", "commit", "delete", "remove",
	"create", "mkdir", "chmod", "chown", "rename", "truncate", "reload",
	"restart", "exec", "apply", "purge", "wipe", "install",
}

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
	callSites := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "startUpdateChecker" {
				callSites++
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
	if callSites == 0 {
		t.Fatalf("startUpdateChecker is declared but called nowhere in main.go: the wiring (and this fence) is dead code")
	}

	// Find the variable that receives updatecheck.NewChecker's result. The
	// "starts a checker" anchor is bound to THAT identifier: a bare `.Start()`
	// on some other value is a decoy, and deleting the real start while leaving
	// a decoy behind must fail here rather than pass.
	checkerVar := ""
	ast.Inspect(wiring.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "NewChecker" {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || !strings.HasSuffix(imports[pkg.Name], "/updatecheck") {
			return true
		}
		if lhs, ok := assign.Lhs[0].(*ast.Ident); ok {
			checkerVar = lhs.Name
		}
		return true
	})

	var startsChecker bool
	var violations []string
	// One call, one message: the exact-path list and the verb prefixes
	// deliberately overlap (os.WriteFile is both), and a duplicate line would
	// bury the second, independent finding.
	seen := map[token.Pos]bool{}
	record := func(pos token.Pos, message string) {
		if seen[pos] {
			return
		}
		seen[pos] = true
		violations = append(violations, message)
	}

	ast.Inspect(wiring.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				break
			}
			pkgPath, resolved := "", false
			if id, ok := sel.X.(*ast.Ident); ok {
				pkgPath, resolved = imports[id.Name]
			}
			full := pkgPath + "." + sel.Sel.Name
			if resolved {
				for _, forbidden := range forbiddenUpdateCalls {
					if full == forbidden {
						record(node.Pos(), fmt.Sprintf("%s at %s", full, fset.Position(node.Pos())))
					}
				}
				if strings.HasPrefix(full, "syscall.") {
					record(node.Pos(), fmt.Sprintf("%s at %s (raw syscall)", full, fset.Position(node.Pos())))
				}
			}
			lower := strings.ToLower(sel.Sel.Name)
			for _, prefix := range writeVerbPrefixes {
				if strings.HasPrefix(lower, prefix) {
					record(node.Pos(), fmt.Sprintf("%s at %s (write / service-control verb)", full, fset.Position(node.Pos())))
					break
				}
			}
			if checkerVar != "" && sel.Sel.Name == "Start" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == checkerVar {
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
					record(node.Pos(), fmt.Sprintf("literal %q at %s", value, fset.Position(node.Pos())))
				}
			}
		}
		return true
	})

	if checkerVar == "" {
		t.Fatalf("startUpdateChecker no longer assigns updatecheck.NewChecker to a variable: re-anchor this fence at the new wiring")
	}
	if !startsChecker {
		t.Fatalf("startUpdateChecker never calls %s.Start(...): the checker is constructed but not started (constructs a checker, starts none)", checkerVar)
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
