package cli

import (
	"reflect"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func TestOwnerLightningUpdatePreservesOwnerPublicKey(t *testing.T) {
	s := newConfigCLIServer(t)
	before := s.configManager.GetIdentities()
	before.PublicIdentities = append(before.PublicIdentities, config_manager.PublicIdentity{
		Name: "owner", PubKey: "existing-owner-public-key", LightningAddress: "old@example.invalid",
	})
	if err := config_manager.SaveIdentities(s.configManager.IdentitiesFilePath, before); err != nil {
		t.Fatal(err)
	}
	if err := s.configManager.ReloadIdentities(); err != nil {
		t.Fatal(err)
	}
	if resp := s.handleOwnerLightningSet("new@example.invalid"); !resp.Success {
		t.Fatal(resp.Error)
	}
	before.PublicIdentities[len(before.PublicIdentities)-1].LightningAddress = "new@example.invalid"
	stored, err := config_manager.LoadIdentities(s.configManager.IdentitiesFilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, before) || !reflect.DeepEqual(s.configManager.GetIdentities(), before) {
		t.Fatal("owner update changed public key, other identities, or signing secrets")
	}
}
