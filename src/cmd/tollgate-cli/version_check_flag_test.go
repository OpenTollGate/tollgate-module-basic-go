package main

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"
)

// The board and the operator both need to be able to force a live release
// check. The cached answer is what `tollgate version` reports by default (a
// poll of a router's CLI must not go out to the internet every time), so the
// ONLY way to ask for a fresh answer over the CLI is an explicit flag.
//
// These tests pin the two halves of that contract: the flag exists on the
// command, and setting it actually reaches the service in the request's Flags
// map — a flag that is declared but never forwarded would look correct in
// --help and silently do nothing.

// startFakeServiceCapturing stands up a one-shot Unix socket service and
// returns a channel carrying the CLI request it received, so a test can assert
// on what the client actually sent rather than on what it meant to send.
func startFakeServiceCapturing(t *testing.T) <-chan CLIMessage {
	t.Helper()
	path := socketPath()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen on fake socket: %v", err)
	}
	received := make(chan CLIMessage, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		var msg CLIMessage
		_ = json.Unmarshal([]byte(line), &msg)
		received <- msg

		data, err := json.Marshal(CLIResponse{Success: true, Message: "version", Timestamp: time.Now()})
		if err != nil {
			return
		}
		_, _ = conn.Write(append(data, '\n'))
	}()

	t.Cleanup(func() {
		listener.Close()
		os.Remove(path)
	})
	return received
}

func resetVersionCmdState(t *testing.T) {
	t.Helper()
	jsonOutput = false
	versionCheck = false
	t.Cleanup(func() {
		jsonOutput = false
		versionCheck = false
	})
}

// Without the flag, no check flag may be sent: the default path must stay the
// cached one, otherwise every monitoring poll would hit GitHub.
func TestVersionCmd_NoCheckFlag_DoesNotRequestALiveCheck(t *testing.T) {
	resetVersionCmdState(t)
	t.Setenv("TOLLGATE_TEST_CONFIG_DIR", shortTestConfigDir(t))
	received := startFakeServiceCapturing(t)

	if err := versionCmd.RunE(versionCmd, []string{}); err != nil {
		t.Fatalf("version must succeed: %v", err)
	}

	msg := <-received
	if v, ok := msg.Flags["check"]; ok && v != "" {
		t.Fatalf("version sent check=%q without --check; the cached path must not request a fetch", v)
	}
}

// With the flag, the request must carry an explicit truthy `check`, which is
// the key src/cli/server.go's updateCheckRequested reads.
func TestVersionCmd_CheckFlag_RequestsALiveCheck(t *testing.T) {
	resetVersionCmdState(t)
	t.Setenv("TOLLGATE_TEST_CONFIG_DIR", shortTestConfigDir(t))
	received := startFakeServiceCapturing(t)

	versionCheck = true
	if err := versionCmd.RunE(versionCmd, []string{}); err != nil {
		t.Fatalf("version --check must succeed: %v", err)
	}

	msg := <-received
	if got := msg.Flags["check"]; got != "true" {
		t.Fatalf("version --check sent check=%q, want \"true\" (server reads this key)", got)
	}
}

// The flag must be declared on the command's own flag set, or cobra refuses to
// parse `tollgate version --check` before RunE is ever reached.
func TestVersionCmd_DeclaresCheckFlag(t *testing.T) {
	if versionCmd.Flags().Lookup("check") == nil {
		t.Fatal("version command has no --check flag; `tollgate version --check` cannot be parsed")
	}
}
