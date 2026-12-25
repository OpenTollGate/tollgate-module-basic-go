package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// fakeUCIWithLists installs a uci shim that supports list operations used by
// the mining pre-auth applier. It keeps a flat file with repeated key=value
// list lines and logs every invocation. Returned state/log live in a temp dir.
func fakeUCIWithLists(t *testing.T) (state, log string) {
	t.Helper()
	dir := t.TempDir()
	state = filepath.Join(dir, "uci.state")
	log = filepath.Join(dir, "uci.log")
	if err := os.WriteFile(state, nil, 0o600); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	uci := `#!/bin/sh
state="` + state + `"
log="` + log + `"
echo "uci $*" >> "$log"
q=0
[ "${1:-}" = "-q" ] && { q=1; shift; }
cmd="${1:-}"; shift || true
case "$cmd" in
  get)
    vals=$(grep -F -- "$1=" "$state" 2>/dev/null | cut -d= -f2-)
    if [ -z "$vals" ]; then [ "$q" = 1 ] || echo "uci: Entry not found" >&2; exit 1; fi
    case "$1" in
      *users_to_router)
        c=$(printf '%s\n' "$vals" | wc -l)
        if [ "$c" -gt 1 ]; then
          printf '%s\n' "$vals" | sed "s/^/'/;s/$/'/" | tr '\n' ' '; echo
        else
          printf '%s\n' "$vals"
        fi ;;
      *) printf '%s\n' "$vals" | tail -n1 ;;
    esac ;;
  set)
    key="${1%%=*}"
    grep -v -F -- "$key=" "$state" > "$state.tmp" 2>/dev/null; mv "$state.tmp" "$state"
    printf '%s\n' "$1" >> "$state" ;;
  add_list)
    key="${1%%=*}"; val="${1#*=}"
    printf '%s=%s\n' "$key" "$val" >> "$state" ;;
  del_list)
    key="${1%%=*}"; val="${1#*=}"
    grep -v -F -x -- "$key=$val" "$state" > "$state.tmp" 2>/dev/null; mv "$state.tmp" "$state" ;;
  commit) : ;;
  *) : ;;
esac
exit 0
`
	p := filepath.Join(dir, "uci")
	if err := os.WriteFile(p, []byte(uci), 0o755); err != nil {
		t.Fatalf("write uci: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return state, log
}

func withFakeNDSReload(t *testing.T) *int {
	t.Helper()
	count := 0
	old := nodogsplashReload
	nodogsplashReload = func() error {
		count++
		return nil
	}
	t.Cleanup(func() { nodogsplashReload = old })
	return &count
}

func TestMiningPreauthAddsNarrowEntryAndIsIdempotent(t *testing.T) {
	state, log := fakeUCIWithLists(t)
	reloads := withFakeNDSReload(t)
	if err := os.WriteFile(state, []byte("nodogsplash.@nodogsplash[0]=nodogsplash\nnodogsplash.@nodogsplash[0].users_to_router=allow tcp port 2121\n"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	cfg := config_manager.NewDefaultConfig()
	cfg.Mining.Enabled = true
	cfg.Mining.Backend = "stratum_v1"
	cfg.Mining.ListenPort = 3333
	cfg.Mining.StratumV1.AllowPreauthStratum = true

	results := applyMiningPreauth(cfg)
	if len(results) != 1 || results[0].Status != statusApplied {
		t.Fatalf("first apply = %+v, want applied", results)
	}
	if *reloads != 1 {
		t.Fatalf("reloads = %d, want 1", *reloads)
	}
	got := uciLog(t, log)
	if !strings.Contains(got, "add_list nodogsplash.@nodogsplash[0].users_to_router=allow tcp port 3333") ||
		!strings.Contains(got, "commit nodogsplash") {
		t.Fatalf("uci log missing add/commit:\n%s", got)
	}

	results = applyMiningPreauth(cfg)
	if len(results) != 1 || results[0].Status != statusUnchanged {
		t.Fatalf("idempotent apply = %+v, want unchanged", results)
	}
	if *reloads != 1 {
		t.Fatalf("idempotent apply reloaded: %d", *reloads)
	}

	// Disabling the flag removes exactly the mining entry, leaving 2121 intact.
	cfg.Mining.StratumV1.AllowPreauthStratum = false
	results = applyMiningPreauth(cfg)
	if len(results) != 1 || results[0].Status != statusApplied {
		t.Fatalf("disable apply = %+v, want applied (removed)", results)
	}
	if *reloads != 2 {
		t.Fatalf("reloads after disable = %d, want 2", *reloads)
	}
	body, _ := os.ReadFile(state)
	if strings.Contains(string(body), "allow tcp port 3333") {
		t.Fatalf("mining entry survived disable: %s", body)
	}
	if !strings.Contains(string(body), "allow tcp port 2121") {
		t.Fatalf("unrelated allow-list entry removed: %s", body)
	}
}

func TestMiningPreauthOffByDefaultWritesNothing(t *testing.T) {
	_, log := fakeUCIWithLists(t)
	reloads := withFakeNDSReload(t)
	// No nodogsplash section: skipped without error.
	results := applyMiningPreauth(config_manager.NewDefaultConfig())
	if len(results) != 1 || results[0].Status != statusSkipped {
		t.Fatalf("default (no NDS) = %+v, want skipped", results)
	}
	if *reloads != 0 {
		t.Fatalf("default reloaded nodogsplash: %d", *reloads)
	}
	if _, err := os.Stat(log); err == nil {
		b, _ := os.ReadFile(log)
		if strings.Contains(string(b), "add_list") || strings.Contains(string(b), "del_list") {
			t.Fatalf("default wrote a list entry:\n%s", b)
		}
	}
}

func TestMiningPreauthOnlyStratumV1(t *testing.T) {
	state, log := fakeUCIWithLists(t)
	withFakeNDSReload(t)
	if err := os.WriteFile(state, []byte("nodogsplash.@nodogsplash[0]=nodogsplash\n"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	cfg := config_manager.NewDefaultConfig()
	cfg.Mining.Enabled = true
	cfg.Mining.Backend = "stratum_v2"
	cfg.Mining.ListenPort = 3333
	cfg.Mining.StratumV1.AllowPreauthStratum = true
	results := applyMiningPreauth(cfg)
	if len(results) != 1 || results[0].Status != statusUnchanged {
		t.Fatalf("stratum_v2 preauth = %+v, want unchanged", results)
	}
	got := uciLog(t, log)
	if strings.Contains(got, "add_list") {
		t.Fatalf("stratum_v2 added a preauth entry:\n%s", got)
	}
}

func TestParseUCIQuotedList(t *testing.T) {
	raw := "'allow tcp port 2121' 'allow tcp port 3333'"
	got := parseUCIQuotedList(raw)
	if len(got) != 2 || got[0] != "allow tcp port 2121" || got[1] != "allow tcp port 3333" {
		t.Fatalf("parse quoted = %#v", got)
	}
	raw = "allow tcp port 2121\nallow udp port 53\n"
	got = parseUCIQuotedList(raw)
	if len(got) != 2 || got[1] != "allow udp port 53" {
		t.Fatalf("parse newline = %#v", got)
	}
}

func TestHandleConfigSavePreservesMiningPoolPassword(t *testing.T) {
	withTempNftablesDir(t)
	s := newConfigCLIServer(t)
	if err := config_manager.SetDotPath(s.configManager, "mining.pool_password", "fixture-pool-secret"); err != nil {
		t.Fatalf("seed pool_password: %v", err)
	}
	cfg := s.configManager.GetConfig()
	if cfg.Mining.PoolPassword != "fixture-pool-secret" {
		t.Fatalf("seed failed")
	}
	// Redacted read path blanks it.
	if got := redactSecretFields(cfg).Mining.PoolPassword; got != "" {
		t.Fatalf("redactSecretFields leaked pool_password %q", got)
	}
	// A wholesale save with the blanked payload keeps the stored secret.
	payload, err := json.Marshal(redactSecretFields(cfg))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	resp := s.handleConfigSave(string(payload))
	if !resp.Success {
		t.Fatalf("config save failed: %s", resp.Error)
	}
	if got := s.configManager.GetConfig().Mining.PoolPassword; got != "fixture-pool-secret" {
		t.Fatalf("config save cleared pool_password: %q", got)
	}
}
