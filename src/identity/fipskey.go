package identity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"
)

// DefaultFIPSKeyPath is where the fips daemon looks for its persistent node
// key when `node.identity.nsec` is not set in fips.yaml (see fips
// src/bin/fips.rs: config nsec > key file > generate). The path is a variable
// so tests can point it at an owned temporary directory.
var DefaultFIPSKeyPath = "/etc/fips/fips.key"

// FIPSKeyPath returns the key path to inspect. TOLLGATE_FIPS_KEY_PATH is the
// test/automation seam; production always uses DefaultFIPSKeyPath.
func FIPSKeyPath() string {
	if p := os.Getenv("TOLLGATE_FIPS_KEY_PATH"); p != "" {
		return p
	}
	return DefaultFIPSKeyPath
}

// FIPSKeyStatus is the public, serialisable view of the node key file. It
// never carries the private key.
type FIPSKeyStatus struct {
	Path            string `json:"path"`
	Present         bool   `json:"present"`
	Npub            string `json:"npub,omitempty"`
	FIPSIPv6        string `json:"fips_ipv6,omitempty"`
	MatchesMerchant *bool  `json:"matches_merchant,omitempty"`
}

// ReadFIPSKey reads and validates a fips node key file. The file may contain
// either an nsec1… bech32 key (what `fipsctl keygen` writes) or a 64-character
// lowercase hex scalar; fips accepts both (`Identity::from_secret_str`).
func ReadFIPSKey(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(string(data))
	if raw == "" {
		return "", fmt.Errorf("%s: empty key file", path)
	}
	if strings.HasPrefix(raw, "nsec1") {
		prefix, value, err := nip19.Decode(raw)
		if err != nil {
			return "", fmt.Errorf("%s: invalid nsec: %w", path, err)
		}
		if prefix != "nsec" {
			return "", fmt.Errorf("%s: expected nsec, got %s", path, prefix)
		}
		hexKey, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("%s: nsec did not decode to a secret key", path)
		}
		raw = hexKey
	}
	if _, err := NpubFromPrivateKey(raw); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return strings.ToLower(raw), nil
}

// InspectFIPSKey reports what the key file holds and whether it is the same
// key as the merchant identity. A missing file is not an error: it means fips
// is not installed or has not generated a key yet.
func InspectFIPSKey(path, merchantPrivHex string) (*FIPSKeyStatus, error) {
	status := &FIPSKeyStatus{Path: path}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return status, nil
		}
		return nil, err
	}
	fipsPriv, err := ReadFIPSKey(path)
	if err != nil {
		return nil, err
	}
	fipsPub, err := nostr.GetPublicKey(fipsPriv)
	if err != nil {
		return nil, fmt.Errorf("%s: derive public key: %w", path, err)
	}
	fipsNpub, err := nip19.EncodePublicKey(fipsPub)
	if err != nil {
		return nil, fmt.Errorf("%s: encode npub: %w", path, err)
	}
	status.Present = true
	status.Npub = fipsNpub
	status.FIPSIPv6 = DeriveFIPSIPv6(fipsPub)

	if merchantPrivHex != "" {
		merchantNpub, err := NpubFromPrivateKey(merchantPrivHex)
		if err != nil {
			return nil, fmt.Errorf("merchant key: %w", err)
		}
		match := merchantNpub == fipsNpub
		status.MatchesMerchant = &match
	}
	return status, nil
}

// ProvisionFIPSKey writes the merchant key as the fips node key, as an nsec
// (the encoding fipsctl uses) plus the world-readable fips.pub beside it. An
// existing, different key is only replaced with force; either way the old key
// is copied to a timestamped backup first.
//
// The caller is responsible for restarting fips: the node's mesh address is
// derived from the key, so a change moves the node.
func ProvisionFIPSKey(path, merchantPrivHex string, force bool) (backupPath string, changed bool, err error) {
	if _, err := NpubFromPrivateKey(merchantPrivHex); err != nil {
		return "", false, fmt.Errorf("merchant key: %w", err)
	}
	if existing, readErr := ReadFIPSKey(path); readErr == nil {
		existingNpub, _ := NpubFromPrivateKey(existing)
		merchantNpub, _ := NpubFromPrivateKey(merchantPrivHex)
		if existingNpub == merchantNpub {
			return "", false, nil
		}
		if !force {
			return "", false, fmt.Errorf("%s already holds a different key (%s); pass --force to replace it", path, existingNpub)
		}
		backupPath, err = backupFile(path, time.Now())
		if err != nil {
			return "", false, fmt.Errorf("back up %s: %w", path, err)
		}
	} else if !os.IsNotExist(readErr) {
		return "", false, readErr
	}

	nsec, err := nip19.EncodePrivateKey(merchantPrivHex)
	if err != nil {
		return "", false, fmt.Errorf("encode nsec: %w", err)
	}
	pubHex, err := nostr.GetPublicKey(merchantPrivHex)
	if err != nil {
		return "", false, fmt.Errorf("derive public key: %w", err)
	}
	npub, err := nip19.EncodePublicKey(pubHex)
	if err != nil {
		return "", false, fmt.Errorf("encode npub: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", false, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	if err := writeFileAtomic(path, []byte(nsec+"\n"), 0o600); err != nil {
		return "", false, err
	}
	pubPath := fipsPubPath(path)
	if err := writeFileAtomic(pubPath, []byte(npub+"\n"), 0o644); err != nil {
		return "", false, err
	}
	return backupPath, true, nil
}

// fipsPubPath returns the public-key path beside a key file: fips writes
// fips.key and fips.pub in the same directory.
func fipsPubPath(keyPath string) string {
	if filepath.Base(keyPath) == "fips.key" {
		return filepath.Join(filepath.Dir(keyPath), "fips.pub")
	}
	return keyPath + ".pub"
}

// backupFile copies path to a timestamped sibling with 0600 permissions and
// returns the backup path.
func backupFile(path string, now time.Time) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	backup := fmt.Sprintf("%s.bak-%s", path, now.UTC().Format("20060102T150405Z"))
	if err := writeFileAtomic(backup, data, 0o600); err != nil {
		return "", err
	}
	return backup, nil
}

// writeFileAtomic writes data through a same-directory temporary file, fsyncs
// it, and renames it into place. A torn fips key would otherwise move the
// node's identity.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".fips-key-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp for %s: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp for %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync temp for %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp for %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %s into place: %w", path, err)
	}
	return nil
}
