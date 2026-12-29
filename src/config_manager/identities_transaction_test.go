package config_manager

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestIdentityTransactionSerializesOwnerAndDotpath(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewConfigManager(filepath.Join(dir, "config.json"), filepath.Join(dir, "install.json"), filepath.Join(dir, "identities.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Pause a transaction after its snapshot is taken. Both other writers must
	// wait for its save/publish, then clone the latest state rather than a stale copy.
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- cm.UpdateIdentities(func(ids *IdentitiesConfig) error {
			close(entered)
			<-release
			ids.PublicIdentities[0].PubKey = "concurrent-metadata"
			return nil
		})
	}()
	<-entered
	ownerStarted := make(chan struct{})
	ownerDone := make(chan error, 1)
	go func() { close(ownerStarted); ownerDone <- cm.SetOwnerLightningAddress("owner@example.com") }()
	<-ownerStarted
	dotStarted := make(chan struct{})
	dotDone := make(chan error, 1)
	go func() {
		close(dotStarted)
		dotDone <- SetDotPath(cm, "identities.public_identities.1.lightning_address", "other@example.com")
	}()
	<-dotStarted
	close(release)
	for _, ch := range []chan error{done, ownerDone, dotDone} {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	ids := cm.GetIdentities()
	owner, err := ids.GetPublicIdentity("owner")
	if err != nil || owner.LightningAddress != "owner@example.com" || ids.PublicIdentities[0].PubKey != "concurrent-metadata" || ids.PublicIdentities[1].LightningAddress != "other@example.com" {
		t.Fatalf("lost concurrent identity mutation: %+v (%v)", ids.PublicIdentities, err)
	}
	disk, err := LoadIdentities(cm.IdentitiesFilePath)
	if err != nil || !reflect.DeepEqual(ids, disk) {
		t.Fatalf("disk/runtime diverged: %v", err)
	}
}

func TestIdentityTransactionFailureDoesNotPublish(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewConfigManager(filepath.Join(dir, "config.json"), filepath.Join(dir, "install.json"), filepath.Join(dir, "identities.json"))
	if err != nil {
		t.Fatal(err)
	}
	before := cm.GetIdentities()
	if err := cm.UpdateIdentities(func(ids *IdentitiesConfig) error {
		ids.PublicIdentities[0].PubKey = "changed"
		return errors.New("reject")
	}); err == nil {
		t.Fatal("accepted rejected mutation")
	}
	if !reflect.DeepEqual(before, cm.GetIdentities()) {
		t.Fatal("published failed mutation")
	}
	cm.IdentitiesFilePath = filepath.Join(dir, "absent", "identities.json")
	if err := cm.SetOwnerLightningAddress("owner@example.com"); err == nil {
		t.Fatal("save unexpectedly succeeded")
	}
	if !reflect.DeepEqual(before, cm.GetIdentities()) {
		t.Fatal("published failed save")
	}
}
