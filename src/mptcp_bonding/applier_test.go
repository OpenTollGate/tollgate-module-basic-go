package mptcp_bonding

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileApplierWritesStateWithoutCredential(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "bond-active.json")
	a := &FileApplier{StatePath: statePath}
	p := Peer{ID: "a", Endpoint: "203.0.113.1:65101", Method: DefaultMethod, Transport: TransportProxyTerminated}
	if err := a.Start(context.Background(), p, "super-secret-credential"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	blob, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if strings.Contains(string(blob), "super-secret-credential") {
		t.Fatalf("credential leaked into state file: %s", blob)
	}
	var st activeSelection
	if err := json.Unmarshal(blob, &st); err != nil {
		t.Fatalf("state is not JSON: %v", err)
	}
	if st.PeerID != "a" || st.Endpoint != p.Endpoint {
		t.Fatalf("state = %+v", st)
	}
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %o, want 600", info.Mode().Perm())
	}
}

func TestFileApplierCommandGetsCredentialOnStdin(t *testing.T) {
	var stdin string
	var env []string
	runner := func(_ context.Context, _ string, in string, e []string) error {
		stdin = in
		env = e
		return nil
	}
	a := &FileApplier{StatePath: filepath.Join(t.TempDir(), "s.json"), Command: "apply", Runner: runner}
	p := Peer{ID: "a", Endpoint: "203.0.113.1:65101", Method: DefaultMethod}
	if err := a.Start(context.Background(), p, "session-credential"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if stdin != "session-credential" {
		t.Fatalf("stdin = %q, want the credential", stdin)
	}
	joined := strings.Join(env, "\n")
	for _, want := range []string{"BOND_ACTION=start", "BOND_PEER_ID=a", "BOND_ENDPOINT=" + p.Endpoint, "BOND_TRANSPORT="} {
		if !strings.Contains(joined, want) {
			t.Errorf("env missing %q: %v", want, env)
		}
	}
	if strings.Contains(joined, "session-credential") {
		t.Error("credential must not be in the environment")
	}

	if err := a.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if stdin != "" {
		t.Errorf("stop stdin = %q, want empty", stdin)
	}
	if !strings.Contains(strings.Join(env, "\n"), "BOND_ACTION=stop") {
		t.Errorf("stop env missing BOND_ACTION=stop: %v", env)
	}
}

func TestFileApplierStopRemovesState(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "bond-active.json")
	a := &FileApplier{StatePath: statePath}
	p := Peer{ID: "a", Endpoint: "203.0.113.1:65101", Method: DefaultMethod}
	if err := a.Start(context.Background(), p, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatal(err)
	}
	if err := a.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("state file still present: %v", err)
	}
}
