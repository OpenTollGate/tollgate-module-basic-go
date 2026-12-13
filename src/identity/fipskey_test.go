package identity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTestKeyFile(t *testing.T, path, contents string, perm os.FileMode) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(contents), perm))
}

func TestReadFIPSKey_HexAndNsec(t *testing.T) {
	priv := goldenPrivKey
	dir := t.TempDir()
	hexPath := filepath.Join(dir, "hex.key")
	writeTestKeyFile(t, hexPath, "  "+priv+"\n", 0o600)

	got, err := ReadFIPSKey(hexPath)
	require.NoError(t, err)
	assert.Equal(t, priv, got)

	nsec, err := nip19.EncodePrivateKey(priv)
	require.NoError(t, err)
	nsecPath := filepath.Join(dir, "nsec.key")
	writeTestKeyFile(t, nsecPath, nsec+"\n", 0o600)

	got, err = ReadFIPSKey(nsecPath)
	require.NoError(t, err)
	assert.Equal(t, priv, got)
}

func TestReadFIPSKey_RejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"empty":    "",
		"short":    "00",
		"not hex":  "zz",
		"bad nsec": "nsec1notavalidkey",
		"npub":     "npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6",
	}
	for name, body := range cases {
		path := filepath.Join(dir, name+".key")
		writeTestKeyFile(t, path, body, 0o600)
		_, err := ReadFIPSKey(path)
		assert.Error(t, err, "case %s must be refused", name)
	}

	_, err := ReadFIPSKey(filepath.Join(dir, "missing.key"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestInspectFIPSKey_MissingIsNotAnError(t *testing.T) {
	dir := t.TempDir()
	status, err := InspectFIPSKey(filepath.Join(dir, "fips.key"), goldenPrivKey)
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.False(t, status.Present)
	assert.Nil(t, status.MatchesMerchant)
	assert.Equal(t, filepath.Join(dir, "fips.key"), status.Path)
}

func TestInspectFIPSKey_MatchesAndDiffers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fips.key")
	other := nostr.GeneratePrivateKey()

	writeTestKeyFile(t, path, other, 0o600)
	status, err := InspectFIPSKey(path, goldenPrivKey)
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.True(t, status.Present)
	require.NotNil(t, status.MatchesMerchant)
	assert.False(t, *status.MatchesMerchant)
	assert.Equal(t, DeriveFIPSIPv6(mustPubHex(t, other)), status.FIPSIPv6)

	writeTestKeyFile(t, path, goldenPrivKey, 0o600)
	status, err = InspectFIPSKey(path, goldenPrivKey)
	require.NoError(t, err)
	require.NotNil(t, status.MatchesMerchant)
	assert.True(t, *status.MatchesMerchant)
	assert.Equal(t, goldenNpub, status.Npub)
}

func TestProvisionFIPSKey_WritesNsecAndPub(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fips.key")

	backup, changed, err := ProvisionFIPSKey(path, goldenPrivKey, false)
	require.NoError(t, err)
	assert.Empty(t, backup)
	assert.True(t, changed, "a first provision writes the key")

	got, err := ReadFIPSKey(path)
	require.NoError(t, err)
	assert.Equal(t, goldenPrivKey, got)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	pub, err := os.ReadFile(fipsPubPath(path))
	require.NoError(t, err)
	assert.Equal(t, goldenNpub+"\n", string(pub))
	pubInfo, err := os.Stat(fipsPubPath(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), pubInfo.Mode().Perm())

	// The nsec is the encoding fipsctl writes, not bare hex.
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(raw), "nsec1"), "fips.key must hold an nsec")
}

func TestProvisionFIPSKey_SameKeyIsNoOp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fips.key")
	_, _, err := ProvisionFIPSKey(path, goldenPrivKey, false)
	require.NoError(t, err)

	backup, changed, err := ProvisionFIPSKey(path, goldenPrivKey, false)
	require.NoError(t, err)
	assert.Empty(t, backup)
	assert.False(t, changed, "an identical key is a no-op")
}

func TestProvisionFIPSKey_RefusesDifferentKeyWithoutForce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fips.key")
	other := nostr.GeneratePrivateKey()
	writeTestKeyFile(t, path, other, 0o600)

	_, _, err := ProvisionFIPSKey(path, goldenPrivKey, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "different key")

	got, err := ReadFIPSKey(path)
	require.NoError(t, err)
	assert.Equal(t, other, got, "a refused provision must not touch the key")
}

func TestProvisionFIPSKey_ForceBacksUpAndReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fips.key")
	other := nostr.GeneratePrivateKey()
	writeTestKeyFile(t, path, other, 0o600)

	backup, changed, err := ProvisionFIPSKey(path, goldenPrivKey, true)
	require.NoError(t, err)
	require.NotEmpty(t, backup)
	assert.True(t, changed)

	backedUp, err := ReadFIPSKey(backup)
	require.NoError(t, err)
	assert.Equal(t, other, backedUp)

	got, err := ReadFIPSKey(path)
	require.NoError(t, err)
	assert.Equal(t, goldenPrivKey, got)

	backupInfo, err := os.Stat(backup)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), backupInfo.Mode().Perm())
}

func TestProvisionFIPSKey_NonStandardPathGetsPubSuffix(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "node.key")
	_, _, err := ProvisionFIPSKey(path, goldenPrivKey, false)
	require.NoError(t, err)
	assert.FileExists(t, path+".pub")
}

func TestFIPSKeyPath_EnvOverride(t *testing.T) {
	t.Setenv("TOLLGATE_FIPS_KEY_PATH", "/tmp/example-fips.key")
	assert.Equal(t, "/tmp/example-fips.key", FIPSKeyPath())
}
