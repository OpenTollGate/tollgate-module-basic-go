package mptcp_bonding

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// TransportApplier starts and stops the transport for one peer.
//
// The Go bond module deliberately does not own the Shadowsocks lifecycle: the
// existing deployment renders that outside. The rehomer therefore talks to
// this seam. FileApplier publishes the decision (and, optionally, runs an
// operator command) so an external applier can converge the transport without
// the rehomer pretending it started something it did not.
type TransportApplier interface {
	Start(ctx context.Context, peer Peer, credential string) error
	Stop(ctx context.Context) error
}

// DefaultStatePath is where FileApplier publishes the active selection.
const DefaultStatePath = "/var/run/tollgate/bond-active.json"

// CommandRunner runs a shell command with stdin and extra environment. Tests
// inject a fake.
type CommandRunner func(ctx context.Context, command, stdin string, env []string) error

// FileApplier writes the active selection atomically and optionally runs a
// command.
//
// The credential is passed to the command on STDIN, never in the environment
// and never in the state file: environment variables are visible to other
// processes, and a runtime secret must not be left at a predictable path.
type FileApplier struct {
	StatePath string
	Command   string
	Runner    CommandRunner
}

func (a *FileApplier) Start(ctx context.Context, peer Peer, credential string) error {
	statePath := a.StatePath
	if statePath == "" {
		statePath = DefaultStatePath
	}
	state := activeSelection{
		PeerID:    peer.ID,
		Endpoint:  peer.Endpoint,
		Method:    peer.Method,
		Transport: peer.Transport,
		UpdatedAt: time.Now().UTC(),
	}
	blob, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("mptcp_bonding: marshal active selection: %w", err)
	}
	if strings.TrimSpace(a.Command) != "" {
		env := []string{
			"BOND_ACTION=start",
			"BOND_PEER_ID=" + peer.ID,
			"BOND_ENDPOINT=" + peer.Endpoint,
			"BOND_METHOD=" + peer.Method,
			"BOND_TRANSPORT=" + peer.Transport,
			"BOND_STATE_PATH=" + statePath,
		}
		if err := a.run(ctx, a.Command, credential, env); err != nil {
			return err
		}
	}
	// Publish only after the transport command succeeded: a state file that
	// names a peer the applier failed to start is worse than no state file.
	return writeFileAtomic(statePath, blob)
}

func (a *FileApplier) Stop(ctx context.Context) error {
	statePath := a.StatePath
	if statePath == "" {
		statePath = DefaultStatePath
	}
	if strings.TrimSpace(a.Command) != "" {
		if err := a.run(ctx, a.Command, "", []string{
			"BOND_ACTION=stop",
			"BOND_STATE_PATH=" + statePath,
		}); err != nil {
			return err
		}
	}
	if err := os.Remove(statePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("mptcp_bonding: remove active selection: %w", err)
	}
	return nil
}

func (a *FileApplier) run(ctx context.Context, command, stdin string, env []string) error {
	if a.Runner != nil {
		return a.Runner(ctx, command, stdin, env)
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Env = append(os.Environ(), env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("mptcp_bonding: apply command failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// writeFileAtomic writes data to path via a temp file in the same directory,
// so a reader never sees a half-written state file.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mptcp_bonding: create state dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".bond-active-*")
	if err != nil {
		return fmt.Errorf("mptcp_bonding: create state temp: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("mptcp_bonding: write state: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("mptcp_bonding: chmod state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("mptcp_bonding: close state: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("mptcp_bonding: publish state: %w", err)
	}
	return nil
}
