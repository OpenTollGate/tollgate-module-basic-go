package config_manager

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNewDefaultIdentitiesConfig_DevAddressesWithoutOwnerPlaceholder(t *testing.T) {
	identities := NewDefaultIdentitiesConfig()
	c08r4d0r, err := identities.GetPublicIdentity("c08r4d0r")
	if err != nil {
		t.Fatalf("default c08r4d0r identity: %v", err)
	}
	if got, want := c08r4d0r.LightningAddress, "npub1c4n9zy3ard6j4920fxect6wa56lyc3jst784fcclvtm27gd4vd7sr75lv2@npubx.cash"; got != want {
		t.Errorf("c08r4d0r Lightning address = %q, want %q", got, want)
	}
	if _, err := identities.GetPublicIdentity("owner"); err == nil {
		t.Fatal("factory identities must not contain an owner payout placeholder")
	}
}

func TestEnsureDefaultIdentities_ClearsLegacyOwnerPlaceholder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identities.json")
	identities := NewDefaultIdentitiesConfig()
	identities.PublicIdentities = append(identities.PublicIdentities, PublicIdentity{
		Name: "owner", LightningAddress: LegacyOwnerLightningAddress,
	})
	if err := SaveIdentities(path, identities); err != nil {
		t.Fatalf("seed identities: %v", err)
	}

	loaded, err := EnsureDefaultIdentities(path)
	if err != nil {
		t.Fatalf("EnsureDefaultIdentities: %v", err)
	}
	owner, err := loaded.GetPublicIdentity("owner")
	if err != nil {
		t.Fatalf("owner identity after migration: %v", err)
	}
	if owner.LightningAddress != "" {
		t.Errorf("legacy owner address = %q, want cleared", owner.LightningAddress)
	}

	reloaded, err := LoadIdentities(path)
	if err != nil {
		t.Fatalf("reload migrated identities: %v", err)
	}
	owner, err = reloaded.GetPublicIdentity("owner")
	if err != nil || owner.LightningAddress != "" {
		t.Fatalf("migration was not durable: owner=%+v err=%v", owner, err)
	}
}

func TestEnsureDefaultIdentities_MigratesOnlyExactFactoryDestinations(t *testing.T) {
	for _, address := range []string{"c3e23eb5e3d00f18b2f4f588@coinos.io", "custom@example.com"} {
		t.Run(address, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "identities.json")
			ids := NewDefaultIdentitiesConfig()
			ids.PublicIdentities[0].LightningAddress = address
			ids.PublicIdentities = append(ids.PublicIdentities, PublicIdentity{Name: "owner", LightningAddress: "operator@example.com"})
			keys := append([]OwnedIdentity(nil), ids.OwnedIdentities...)
			if err := SaveIdentities(path, ids); err != nil {
				t.Fatal(err)
			}
			loaded, err := EnsureDefaultIdentities(path)
			if err != nil {
				t.Fatal(err)
			}
			want := address
			if address == "c3e23eb5e3d00f18b2f4f588@coinos.io" {
				want = NewDefaultIdentitiesConfig().PublicIdentities[0].LightningAddress
			}
			if loaded.PublicIdentities[0].LightningAddress != want || !reflect.DeepEqual(keys, loaded.OwnedIdentities) || !loaded.OwnerLightningSet() {
				t.Fatalf("migration changed unrelated identity state: %+v", loaded.PublicIdentities)
			}
			reloaded, err := LoadIdentities(path)
			if err != nil || !reflect.DeepEqual(loaded, reloaded) {
				t.Fatalf("not durable: %v", err)
			}
			before, _ := os.ReadFile(path)
			if _, err := EnsureDefaultIdentities(path); err != nil {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatal("migration not idempotent")
			}
		})
	}
}

func TestEnsureDefaultIdentities_RejectsUnreadablePath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "identities.json")
	ids := NewDefaultIdentitiesConfig()
	ids.PublicIdentities = append(ids.PublicIdentities, PublicIdentity{Name: "owner", LightningAddress: LegacyOwnerLightningAddress})
	if err := SaveIdentities(path, ids); err != nil {
		t.Fatal(err)
	}
	// The durable writer must not follow/replace an unexpected directory target.
	if err := os.Mkdir(filepath.Join(dir, "blocked"), 0700); err != nil {
		t.Fatal(err)
	}
	// Unreadable/invalid paths must fail closed rather than returning defaults.
	if _, err := EnsureDefaultIdentities(filepath.Join(dir, "blocked")); err == nil {
		t.Fatal("accepted directory")
	}
}
