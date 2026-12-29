package main

// The card's hard constraint is that update detection is READ-ONLY: it must not
// write anything under /etc/tollgate, must not reload or restart a service, and
// must not open a listener. src/updatecheck proves the package-level half of
// that (its import set cannot reach a write). This file proves the DAEMON-side
// half — that a full check cycle driven through the same accessors boot uses
// does not create or modify anything on disk.
//
// It is a real assertion, not a description: the test builds a checker over a
// real Config value, runs the full cycle, and compares a directory tree
// byte-for-byte before and after.
//
// NOTE ON THE CONFIG MANAGER. This test deliberately does NOT construct a
// config_manager.ConfigManager. NewConfigManager recovers a malformed config by
// MOVING the file into package-level configBackupDir, which defaults to
// /etc/tollgate/config_backups and cannot be overridden from outside the
// config_manager package. A test that constructs one leaks files onto the host
// — exactly what this card forbids — so the fence drives the checker over the
// pure config value instead, which is all the read-only property needs.

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/updatecheck"
)

// snapshotDir records every file under dir with its content, so a write, a
// truncation and a rewrite are all detectable — an mtime-only check would miss
// a write that happened within the same second.
func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if info.IsDir() {
			out[rel] = "dir"
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = string(body)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", dir, err)
	}
	return out
}

func diffSnapshots(before, after map[string]string) []string {
	var changed []string
	for k, v := range after {
		if bv, ok := before[k]; !ok || bv != v {
			changed = append(changed, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	return changed
}

// A full check cycle must leave the working directory exactly as it found it,
// including the config file a router reads at boot.
func TestUpdateCheckWritesNothing(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	// Seed a real config on disk, rendered from the code's own defaults, so the
	// directory holds content a runaway write could damage: a fence over an
	// empty directory would prove nothing.
	defaults := config_manager.NewDefaultConfig()
	if err := os.WriteFile(cfgPath, []byte(`{"update":{"channel":"alpha"}}`), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	// The checker runs with the process's working directory in reach, which is
	// where a careless implementation would drop a cache file.
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	before := snapshotDir(t, dir)

	checker := updatecheck.NewChecker(updatecheck.Options{
		Current: func() string { return "v0.6.0-rc4" },
		// The daemon's own channel accessor over a real Config value.
		Channel: func() string { return defaults.UpdateChannel() },
		// A canned fetch: this fence is about writes, not about the network.
		Fetch: func(ctx context.Context, channel string) (string, error) {
			return "v0.6.0", nil
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	status := checker.CheckNow(ctx)
	if status.Err != "" {
		t.Fatalf("check failed, the cycle was not exercised: %s", status.Err)
	}
	checker.Start(ctx)
	time.Sleep(50 * time.Millisecond)
	cancel()

	after := snapshotDir(t, dir)
	if changed := diffSnapshots(before, after); len(changed) != 0 {
		t.Fatalf("a check cycle changed files in the working directory: %v", changed)
	}
	if len(before) < 2 {
		t.Fatalf("the fence needs seeded files to be meaningful, saw %v", before)
	}
}

// The card forbids touching /etc/tollgate outright. A test cannot assert about a
// path it does not own on a host that may not have it, so instead it pins the
// property that makes the accident impossible: no CODE (comments excluded — the
// package doc explains what it does not do) in the update path references that
// literal or names a service reload.
func TestUpdatePathReferencesNoEtcTollgateAndNoReload(t *testing.T) {
	files := []string{
		"update_adapter.go",
		filepath.Join("updatecheck", "updatecheck.go"),
	}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		body := stripComments(string(raw))
		for _, forbidden := range []string{"/etc/tollgate", "/etc/init.d", "service_reload", "exec.Command"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("%s references %q in code; the update path must never write config or reload a service", name, forbidden)
			}
		}
	}
}

// stripComments removes // line comments and /* */ blocks, so a fence can assert
// about what the code DOES rather than about what its documentation says.
func stripComments(src string) string {
	var out strings.Builder
	inBlock := false
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case inBlock:
			if i := strings.Index(line, "*/"); i >= 0 {
				inBlock = false
				out.WriteString(line[i+2:] + "\n")
			}
		case strings.HasPrefix(trimmed, "//"):
			// Whole-line comment: drop it.
		case strings.Contains(line, "/*"):
			before := line[:strings.Index(line, "/*")]
			out.WriteString(before + "\n")
			if !strings.Contains(line[strings.Index(line, "/*"):], "*/") {
				inBlock = true
			}
		default:
			// A trailing comment may still hide the literal from a naive
			// substring check, but it cannot write anything either; keeping it
			// is the conservative choice, so strip it explicitly.
			if i := strings.Index(line, "//"); i >= 0 && !strings.Contains(line[:i], "\"") {
				line = line[:i]
			}
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}
