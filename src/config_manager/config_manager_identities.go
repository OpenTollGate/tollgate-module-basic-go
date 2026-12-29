package config_manager

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/nbd-wtf/go-nostr"
)

// IdentitiesConfig holds all user and system identities.
type IdentitiesConfig struct {
	ConfigVersion    string           `json:"config_version"`
	OwnedIdentities  []OwnedIdentity  `json:"owned_identities"`
	PublicIdentities []PublicIdentity `json:"public_identities"`
}

// OwnedIdentity represents an identity with a private key.
type OwnedIdentity struct {
	Name       string `json:"name"`
	PrivateKey string `json:"privatekey"`
}

// PublicIdentity represents a public-facing identity.
type PublicIdentity struct {
	Name             string `json:"name"`
	PubKey           string `json:"pubkey,omitempty"`
	LightningAddress string `json:"lightning_address,omitempty"`
}

// LegacyOwnerLightningAddress was a package placeholder, not an operator's
// destination. Existing configurations carrying it are migrated to an unset
// owner so that funds cannot be sent to a destination the operator never chose.
const LegacyOwnerLightningAddress = "tollgate@minibits.cash"

// NewDefaultIdentitiesConfig creates an IdentitiesConfig with default values.
func NewDefaultIdentitiesConfig() *IdentitiesConfig {
	merchantPrivateKey := nostr.GeneratePrivateKey()

	return &IdentitiesConfig{
		ConfigVersion: "v0.0.1",
		OwnedIdentities: []OwnedIdentity{
			{
				Name:       "merchant",
				PrivateKey: merchantPrivateKey,
			},
		},
		PublicIdentities: []PublicIdentity{
			{
				Name:             "c08r4d0r",
				PubKey:           "not currently used",
				LightningAddress: "npub1c4n9zy3ard6j4920fxect6wa56lyc3jst784fcclvtm27gd4vd7sr75lv2@npubx.cash",
			},
			{
				Name:             "amperstrand",
				PubKey:           "not currently used",
				LightningAddress: "f1cf0dbfae878ab4ff1a24fab1c6b2712a93ef8b5d8090fde6de738b1f62f16a@lnurl.psbt.me",
			},
			{
				Name:             "origami74",
				PubKey:           "not currently used",
				LightningAddress: "iwillnot@getalby.com",
			},
		},
	}
}

// LoadIdentities loads and parses identities.json.
func LoadIdentities(filePath string) (*IdentitiesConfig, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	var identitiesConfig IdentitiesConfig
	err = json.Unmarshal(data, &identitiesConfig)
	if err != nil {
		return nil, err
	}
	return &identitiesConfig, nil
}

// SaveIdentities is the low-level writer for initialization/migration or an
// exclusively owned file. Runtime mutations must use ConfigManager.UpdateIdentities
// so concurrent writers serialize their read-modify-save-publish transaction.
// SaveIdentities saves identities.json durably (writeFileDurably: temp +
// fsync + rename): identities.json carries the Nostr signing key and the
// operator's payout Lightning addresses, and a torn write here routes the
// loader into backup-and-factory-defaults — a silent identity swap plus a
// misaddressed payout target (#505 audit).
func SaveIdentities(filePath string, identitiesConfig *IdentitiesConfig) error {
	data, err := json.MarshalIndent(identitiesConfig, "", "  ")
	if err != nil {
		return err
	}
	return writeFileDurably(filePath, data)
}

// EnsureDefaultIdentities ensures a default identities.json exists, loading from file if present.
func EnsureDefaultIdentities(filePath string) (*IdentitiesConfig, error) {
	defaultIdentitiesConfig := NewDefaultIdentitiesConfig()

	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return defaultIdentitiesConfig, SaveIdentities(filePath, defaultIdentitiesConfig)
		}
		return nil, err
	}

	var identitiesConfig IdentitiesConfig
	if err := json.Unmarshal(data, &identitiesConfig); err != nil || identitiesConfig.ConfigVersion != defaultIdentitiesConfig.ConfigVersion {
		if backupErr := backupAndLog(filePath, configBackupDir, "identities", defaultIdentitiesConfig.ConfigVersion); backupErr != nil {
			log.Printf("CRITICAL: Failed to backup and remove invalid identities config: %v", backupErr)
			return nil, backupErr
		}
		return defaultIdentitiesConfig, SaveIdentities(filePath, defaultIdentitiesConfig)
	}

	// A historic factory value was never a payout address selected by this
	// router's owner. Clear it durably on read rather than continuing to route
	// money there after upgrade. A real owner address is left untouched.
	changed := false
	// Migrate only the exact former factory developer destination. Custom
	// destinations and all signing keys survive the upgrade unchanged.
	for i := range identitiesConfig.PublicIdentities {
		id := &identitiesConfig.PublicIdentities[i]
		if id.Name == "c08r4d0r" && id.LightningAddress == "c3e23eb5e3d00f18b2f4f588@coinos.io" {
			factory, _ := defaultIdentitiesConfig.GetPublicIdentity("c08r4d0r")
			id.LightningAddress = factory.LightningAddress
			changed = true
		}
	}
	if owner, err := identitiesConfig.GetPublicIdentity("owner"); err == nil && owner.LightningAddress == LegacyOwnerLightningAddress {
		for i := range identitiesConfig.PublicIdentities {
			if identitiesConfig.PublicIdentities[i].Name == "owner" {
				identitiesConfig.PublicIdentities[i].LightningAddress = ""
				break
			}
		}
		changed = true
		log.Printf("WARNING: clearing legacy owner payout placeholder; set the owner's Lightning address before keeping revenue")
	}
	if changed {
		if err := SaveIdentities(filePath, &identitiesConfig); err != nil {
			return nil, fmt.Errorf("migrate payout identities: %w", err)
		}
	}
	return &identitiesConfig, nil
}

// OwnerLightningSet reports whether the operator has configured a non-empty
// payout Lightning address. It deliberately exposes only setup state, never an
// address, to untrusted portal clients.
func (ic *IdentitiesConfig) OwnerLightningSet() bool {
	if ic == nil {
		return false
	}
	owner, err := ic.GetPublicIdentity("owner")
	return err == nil && strings.TrimSpace(owner.LightningAddress) != ""
}

// GetPublicIdentity retrieves a PublicIdentity by name.
func (ic *IdentitiesConfig) GetPublicIdentity(name string) (*PublicIdentity, error) {
	for _, id := range ic.PublicIdentities {
		if id.Name == name {
			return &id, nil
		}
	}
	return nil, fmt.Errorf("public identity not found: %s", name)
}

// GetOwnedIdentity retrieves an OwnedIdentity by name.
func (ic *IdentitiesConfig) GetOwnedIdentity(name string) (*OwnedIdentity, error) {
	for _, id := range ic.OwnedIdentities {
		if id.Name == name {
			return &id, nil
		}
	}
	return nil, fmt.Errorf("owned identity not found: %s", name)
}
