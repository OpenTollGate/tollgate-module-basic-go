package config_manager

import (
	"path/filepath"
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
