package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func resetOwnerLightningCmdState(t *testing.T) {
	t.Helper()
	oldJSONOutput := jsonOutput
	jsonOutput = false
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		jsonOutput = oldJSONOutput
	})
}

func TestConfigSetOwnerLightningCmd_ForwardsAddress(t *testing.T) {
	resetOwnerLightningCmdState(t)
	t.Setenv("TOLLGATE_TEST_CONFIG_DIR", shortTestConfigDir(t))
	received := startFakeServiceCapturing(t)

	const address = "owner@example.com"
	rootCmd.SetArgs([]string{"config", "set-owner-lightning", address})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("config set-owner-lightning must succeed: %v", err)
	}

	select {
	case msg := <-received:
		if msg.Command != "config" {
			t.Errorf("command = %q, want config", msg.Command)
		}
		if want := []string{"set-owner-lightning", address}; !reflect.DeepEqual(msg.Args, want) {
			t.Errorf("args = %q, want %q", msg.Args, want)
		}
		if len(msg.Flags) != 0 {
			t.Errorf("unexpected flags: %v", msg.Flags)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("service did not receive the command")
	}
}

func TestConfigSetOwnerLightningCmd_RequiresExactlyOneAddress(t *testing.T) {
	resetOwnerLightningCmdState(t)
	// No service is listening: argument validation must reject these commands
	// before attempting to forward anything to the daemon.
	t.Setenv("TOLLGATE_TEST_CONFIG_DIR", shortTestConfigDir(t))
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "missing", want: "accepts 1 arg(s), received 0"},
		{name: "extra", args: []string{"owner@example.com", "extra@example.com"}, want: "accepts 1 arg(s), received 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rootCmd.SetArgs(append([]string{"config", "set-owner-lightning"}, tc.args...))
			err := rootCmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
