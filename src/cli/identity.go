package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/identity"
	"github.com/nbd-wtf/go-nostr"
)

// identityStatusView is the serialisable answer to `tollgate identity status`.
// It carries public keys and derived addresses only; never a private key.
type identityStatusView struct {
	MerchantNpub     string                  `json:"merchant_npub"`
	MerchantFIPSIPv6 string                  `json:"merchant_fips_ipv6"`
	FIPS             *identity.FIPSKeyStatus `json:"fips"`
}

// identityAdoptResult is the answer to `tollgate identity adopt-fips`.
type identityAdoptResult struct {
	OldNpub         string `json:"old_npub"`
	NewNpub         string `json:"new_npub"`
	FIPSIPv6        string `json:"fips_ipv6"`
	Backup          string `json:"backup,omitempty"`
	RestartRequired bool   `json:"restart_required"`
	Warning         string `json:"warning,omitempty"`
}

// identityProvisionResult is the answer to `tollgate identity provision-fips`.
type identityProvisionResult struct {
	Path                string `json:"path"`
	Backup              string `json:"backup,omitempty"`
	Npub                string `json:"npub"`
	FIPSIPv6            string `json:"fips_ipv6"`
	RestartFIPSRequired bool   `json:"restart_fips_required"`
	Warning             string `json:"warning,omitempty"`
}

// handleIdentityCommand is the socket-side implementation of the `identity`
// command. The identity commands are deliberately explicit: changing the
// merchant key is a migration, not a side effect of reading a status.
func (s *CLIServer) handleIdentityCommand(args []string, flags map[string]string) CLIResponse {
	if s.configManager == nil {
		return identityError("identity: configuration manager is not available")
	}
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "status":
		return s.handleIdentityStatus(flags)
	case "adopt-fips":
		return s.handleIdentityAdoptFIPS(flags)
	case "provision-fips":
		return s.handleIdentityProvisionFIPS(flags)
	default:
		return identityError(fmt.Sprintf("unknown identity subcommand %q (supported: status, adopt-fips, provision-fips)", sub))
	}
}

func identityError(msg string) CLIResponse {
	return CLIResponse{Success: false, Error: msg, Timestamp: time.Now()}
}

func (s *CLIServer) merchantIdentity() (*config_manager.OwnedIdentity, error) {
	ids := s.configManager.GetIdentities()
	if ids == nil {
		return nil, fmt.Errorf("identities configuration is not loaded")
	}
	for i := range ids.OwnedIdentities {
		if ids.OwnedIdentities[i].Name == "merchant" {
			return &ids.OwnedIdentities[i], nil
		}
	}
	return nil, fmt.Errorf("no owned identity named %q", "merchant")
}

func (s *CLIServer) handleIdentityStatus(flags map[string]string) CLIResponse {
	merchant, err := s.merchantIdentity()
	if err != nil {
		return identityError(err.Error())
	}
	merchantNpub, err := identity.NpubFromPrivateKey(merchant.PrivateKey)
	if err != nil {
		return identityError(fmt.Sprintf("merchant key: %v", err))
	}
	path := identityKeyPath(flags)
	status, err := identity.InspectFIPSKey(path, merchant.PrivateKey)
	if err != nil {
		return identityError(err.Error())
	}
	view := identityStatusView{
		MerchantNpub:     merchantNpub,
		MerchantFIPSIPv6: identity.DeriveFIPSIPv6(pubHexFromPriv(merchant.PrivateKey)),
		FIPS:             status,
	}
	message := "merchant and FIPS identities differ"
	if status.MatchesMerchant != nil && *status.MatchesMerchant {
		message = "merchant and FIPS identities match"
	} else if !status.Present {
		message = "no FIPS key found; fips is not installed or has not generated a key"
	}
	return CLIResponse{Success: true, Message: message, Data: view, Timestamp: time.Now()}
}

func (s *CLIServer) handleIdentityAdoptFIPS(flags map[string]string) CLIResponse {
	path := identityKeyPath(flags)
	fipsPriv, err := identity.ReadFIPSKey(path)
	if err != nil {
		return identityError(fmt.Sprintf("cannot read %s: %v", path, err))
	}
	merchant, err := s.merchantIdentity()
	if err != nil {
		return identityError(err.Error())
	}
	oldNpub, err := identity.NpubFromPrivateKey(merchant.PrivateKey)
	if err != nil {
		return identityError(fmt.Sprintf("merchant key: %v", err))
	}
	fipsNpub, err := identity.NpubFromPrivateKey(fipsPriv)
	if err != nil {
		return identityError(fmt.Sprintf("fips key: %v", err))
	}
	if oldNpub == fipsNpub {
		return CLIResponse{
			Success: true,
			Message: "merchant identity already uses the FIPS key; nothing to do",
			Data: identityAdoptResult{
				OldNpub:  oldNpub,
				NewNpub:  fipsNpub,
				FIPSIPv6: identity.DeriveFIPSIPv6(pubHexFromPriv(fipsPriv)),
			},
			Timestamp: time.Now(),
		}
	}

	ids := s.configManager.GetIdentities()
	replaced := false
	for i := range ids.OwnedIdentities {
		if ids.OwnedIdentities[i].Name == "merchant" {
			ids.OwnedIdentities[i].PrivateKey = fipsPriv
			replaced = true
			break
		}
	}
	if !replaced {
		return identityError(fmt.Sprintf("no owned identity named %q", "merchant"))
	}

	backup, err := backupIdentities(s.configManager.IdentitiesFilePath, time.Now())
	if err != nil {
		return identityError(fmt.Sprintf("back up identities.json: %v", err))
	}
	if err := config_manager.SaveIdentities(s.configManager.IdentitiesFilePath, ids); err != nil {
		return identityError(fmt.Sprintf("save identities.json: %v", err))
	}
	if err := s.configManager.ReloadIdentities(); err != nil {
		return identityError(fmt.Sprintf("identities.json was written but could not be reloaded (%v); restart the service", err))
	}

	return CLIResponse{
		Success: true,
		Message: "merchant identity now uses the FIPS key; restart the service to refresh the /identity routes",
		Data: identityAdoptResult{
			OldNpub:         oldNpub,
			NewNpub:         fipsNpub,
			FIPSIPv6:        identity.DeriveFIPSIPv6(pubHexFromPriv(fipsPriv)),
			Backup:          backup,
			RestartRequired: true,
			Warning:         "The merchant npub changed. Update any trust allowlist that pins the old npub, and back up /etc/fips/fips.key: the TollGate mnemonic no longer recovers this identity.",
		},
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleIdentityProvisionFIPS(flags map[string]string) CLIResponse {
	merchant, err := s.merchantIdentity()
	if err != nil {
		return identityError(err.Error())
	}
	path := identityKeyPath(flags)
	force := flags["force"] == "true" || flags["force"] == "1"
	backup, changed, err := identity.ProvisionFIPSKey(path, merchant.PrivateKey, force)
	if err != nil {
		return identityError(err.Error())
	}
	npub, err := identity.NpubFromPrivateKey(merchant.PrivateKey)
	if err != nil {
		return identityError(fmt.Sprintf("merchant key: %v", err))
	}
	message := "FIPS key provisioned from the merchant identity; restart fips to apply it"
	if !changed {
		message = "FIPS key already matches the merchant identity; nothing to do"
	}
	return CLIResponse{
		Success: true,
		Message: message,
		Data: identityProvisionResult{
			Path:                path,
			Backup:              backup,
			Npub:                npub,
			FIPSIPv6:            identity.DeriveFIPSIPv6(pubHexFromPriv(merchant.PrivateKey)),
			RestartFIPSRequired: changed,
			Warning:             "The FIPS mesh address follows the key. Changing it moves the node: peers and allowlists keyed by the old address must be updated.",
		},
		Timestamp: time.Now(),
	}
}

func identityKeyPath(flags map[string]string) string {
	if flags != nil {
		if p := flags["path"]; p != "" {
			return p
		}
	}
	return identity.FIPSKeyPath()
}

// pubHexFromPriv derives the hex public key for an already validated private
// key. Callers validate the key first; an empty string only appears for a key
// that could not be derived, which they surface as an error.
func pubHexFromPriv(privHex string) string {
	pubHex, err := nostr.GetPublicKey(privHex)
	if err != nil {
		return ""
	}
	return pubHex
}

// backupIdentities copies identities.json to a timestamped sibling with 0600
// permissions. It is deliberately a plain copy: the caller has already loaded
// and validated the file, and a failed save leaves the original untouched.
func backupIdentities(path string, now time.Time) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	backup := fmt.Sprintf("%s.bak-%d", path, now.UTC().UnixNano())
	if err := os.MkdirAll(filepath.Dir(backup), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(backup, data, 0o600); err != nil {
		return "", err
	}
	return backup, nil
}
