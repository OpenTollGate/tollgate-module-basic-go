package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func ownerLightningStatus(t *testing.T, s *CLIServer, want bool) {
	t.Helper()
	resp := s.handleConfigGet()
	if !resp.Success {
		t.Fatalf("config get: %s", resp.Error)
	}
	data := resp.Data.(map[string]interface{})
	if got, ok := data["owner_lightning_set"].(bool); !ok || got != want {
		t.Fatalf("owner_lightning_set = %v, want boolean %v", data["owner_lightning_set"], want)
	}
	payload, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range s.configManager.GetIdentities().OwnedIdentities {
		if id.PrivateKey != "" && strings.Contains(string(payload), id.PrivateKey) {
			t.Fatal("config get leaked a signing key")
		}
	}
}

func TestOwnerLightningCreateUpdateDurableAndPreservesIdentities(t *testing.T) {
	s := newConfigCLIServer(t)
	before := s.configManager.GetIdentities()
	// Exercise creation even if the defaults later acquire an empty owner entry.
	public := before.PublicIdentities[:0]
	for _, id := range before.PublicIdentities {
		if id.Name != "owner" {
			public = append(public, id)
		}
	}
	before.PublicIdentities = public
	if err := config_manager.SaveIdentities(s.configManager.IdentitiesFilePath, before); err != nil {
		t.Fatal(err)
	}
	if err := s.configManager.ReloadIdentities(); err != nil {
		t.Fatal(err)
	}
	ownerLightningStatus(t, s, false)
	for _, address := range []string{"alice@example.invalid", "bob+tips@EXAMPLE.invalid:8443"} {
		resp := s.handleConfigCommand([]string{"set-owner-lightning", "  " + address + "\n"}, nil)
		if !resp.Success {
			t.Fatalf("set owner: %s", resp.Error)
		}
		stored, err := config_manager.LoadIdentities(s.configManager.IdentitiesFilePath)
		if err != nil {
			t.Fatal(err)
		}
		want := *before
		want.PublicIdentities = append(append([]config_manager.PublicIdentity(nil), before.PublicIdentities...), config_manager.PublicIdentity{Name: "owner", LightningAddress: address})
		if !reflect.DeepEqual(stored, &want) || !reflect.DeepEqual(s.configManager.GetIdentities(), &want) {
			t.Fatal("owner update changed unrelated identities or did not reach disk/runtime")
		}
		// Reload through a fresh manager to cover persistence across restarts.
		cm, err := config_manager.NewConfigManager(s.configManager.ConfigFilePath, s.configManager.InstallFilePath, s.configManager.IdentitiesFilePath)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cm.GetIdentities(), &want) {
			t.Fatal("owner update did not survive fresh manager load")
		}
		ownerLightningStatus(t, s, true)
		payload, err := json.Marshal(resp)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range before.OwnedIdentities {
			if id.PrivateKey != "" && strings.Contains(string(payload), id.PrivateKey) {
				t.Fatal("setter response leaked signing key")
			}
		}
	}
}

func TestOwnerLightningRejectsInvalidWithoutChangingState(t *testing.T) {
	s := newConfigCLIServer(t)
	if resp := s.handleOwnerLightningSet("existing@example.invalid"); !resp.Success {
		t.Fatal(resp.Error)
	}
	before := s.configManager.GetIdentities()
	fileBefore, err := os.ReadFile(s.configManager.IdentitiesFilePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{
		"", " \t\n", "alice", "@example.com", "alice@", "a@b@c", "LNURL1DP68GURN8GHJ7", "lnbc1000invoice",
		"https://example.com/lnurl", "lightning:alice@example.com", "alice @example.com", "alice@exam ple.com", "alice\n@example.com", "alice\x00@example.com",
		"alice/path@example.com", "alice?x@example.com", "alice#x@example.com", "alice%2fpath@example.com", "alice@example.com/path", "alice@example.com?x", "alice@example.com#x", "alice@example.com/", "alice@https://example.com",
		"alice@[example.com]", "alice@.example.com", "alice@example..com", "alice@-example.com", "alice@example_.com", "alice@example.com:", "alice@example.com:0", "alice@example.com:65536", "alice@example.com:nope",
	} {
		t.Run(address, func(t *testing.T) {
			if resp := s.handleOwnerLightningSet(address); resp.Success || resp.Error == "" {
				t.Fatal("invalid address accepted or no error returned")
			}
			after, err := os.ReadFile(s.configManager.IdentitiesFilePath)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(fileBefore) || !reflect.DeepEqual(s.configManager.GetIdentities(), before) {
				t.Fatal("invalid address changed disk or runtime identities")
			}
		})
	}
	ownerLightningStatus(t, s, true)
}

func TestOwnerLightningSaveFailureLeavesRuntimeUnchanged(t *testing.T) {
	s := newConfigCLIServer(t)
	before := s.configManager.GetIdentities()
	originalPath := s.configManager.IdentitiesFilePath
	fileBefore, err := os.ReadFile(originalPath)
	if err != nil {
		t.Fatal(err)
	}
	// A regular file cannot act as the parent directory, even when run as root.
	s.configManager.IdentitiesFilePath = filepath.Join(originalPath, "identities.json")
	if resp := s.handleOwnerLightningSet("alice@example.invalid"); resp.Success {
		t.Fatal("save to invalid path unexpectedly succeeded")
	}
	after, err := os.ReadFile(originalPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(fileBefore) || !reflect.DeepEqual(s.configManager.GetIdentities(), before) {
		t.Fatal("failed save changed disk or runtime identities")
	}
}

func TestOwnerLightningValidationAcceptsSupportedAddressSyntax(t *testing.T) {
	for _, address := range []string{"alice@example.invalid", "bob+tips@EXAMPLE.invalid:8443", "npub1abc@npubx.cash", "alice@192.0.2.1", "alice@[2001:db8::1]:443"} {
		if err := validateOwnerLightningAddress(address); err != nil {
			t.Errorf("%q: %v", address, err)
		}
	}
}
