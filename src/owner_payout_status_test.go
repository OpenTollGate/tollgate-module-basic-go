package main

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func TestOwnerPayoutStatusOnlyExposesBoolean(t *testing.T) {
	old := configManager
	t.Cleanup(func() { configManager = old })
	configManager = nil
	check := func(want bool) {
		t.Helper()
		w := httptest.NewRecorder()
		handleOwnerPayoutStatus(w, httptest.NewRequest("GET", "/owner-payout-status", nil))
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected response: %v", w.Result())
		}
		var got map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got["owner_lightning_set"] != want {
			t.Fatalf("status disclosed extra data or wrong state: %s", w.Body.String())
		}
	}
	check(false)
	dir := t.TempDir()
	cm, err := config_manager.NewConfigManager(filepath.Join(dir, "config.json"), filepath.Join(dir, "install.json"), filepath.Join(dir, "identities.json"))
	if err != nil {
		t.Fatal(err)
	}
	configManager = cm
	check(false)
	for _, address := range []string{" ", "private-destination@example.com"} {
		ids := cm.GetIdentities()
		ids.PublicIdentities = append(ids.PublicIdentities, config_manager.PublicIdentity{Name: "owner", LightningAddress: address})
		if err := config_manager.SaveIdentities(cm.IdentitiesFilePath, ids); err != nil {
			t.Fatal(err)
		}
		if err := cm.ReloadIdentities(); err != nil {
			t.Fatal(err)
		}
		check(address != " ")
		// Remove owner before the next case rather than inserting duplicate names.
		ids = cm.GetIdentities()
		ids.PublicIdentities = ids.PublicIdentities[:len(ids.PublicIdentities)-1]
		if err := config_manager.SaveIdentities(cm.IdentitiesFilePath, ids); err != nil {
			t.Fatal(err)
		}
		if err := cm.ReloadIdentities(); err != nil {
			t.Fatal(err)
		}
	}
}
