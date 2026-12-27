package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/identity"
	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newIdentityTestServer builds a CLIServer with a real ConfigManager over an
// owned temporary directory and points the fips key seam at the same
// directory. No production path is touched.
func newIdentityTestServer(t *testing.T) (*CLIServer, string, string) {
	t.Helper()
	dir := t.TempDir()
	cm, err := config_manager.NewConfigManager(
		filepath.Join(dir, "config.json"),
		filepath.Join(dir, "install.json"),
		filepath.Join(dir, "identities.json"),
	)
	require.NoError(t, err)
	fipsPath := filepath.Join(dir, "fips.key")
	t.Setenv("TOLLGATE_FIPS_KEY_PATH", fipsPath)
	return &CLIServer{configManager: cm}, fipsPath, dir
}

func merchantKey(t *testing.T, s *CLIServer) string {
	t.Helper()
	id, err := s.merchantIdentity()
	require.NoError(t, err)
	require.NotEmpty(t, id.PrivateKey)
	return id.PrivateKey
}

func TestIdentityStatus_MissingFIPSKey(t *testing.T) {
	s, _, _ := newIdentityTestServer(t)

	resp := s.handleIdentityCommand([]string{"status"}, nil)
	require.True(t, resp.Success, resp.Error)
	view, ok := resp.Data.(identityStatusView)
	require.True(t, ok)
	assert.NotEmpty(t, view.MerchantNpub)
	assert.NotEmpty(t, view.MerchantFIPSIPv6)
	require.NotNil(t, view.FIPS)
	assert.False(t, view.FIPS.Present)
	assert.Nil(t, view.FIPS.MatchesMerchant)
}

func TestIdentityStatus_MatchAndMismatch(t *testing.T) {
	s, fipsPath, _ := newIdentityTestServer(t)
	merchant := merchantKey(t, s)

	_, _, err := identity.ProvisionFIPSKey(fipsPath, merchant, false)
	require.NoError(t, err)
	resp := s.handleIdentityCommand([]string{"status"}, nil)
	require.True(t, resp.Success, resp.Error)
	view := resp.Data.(identityStatusView)
	require.NotNil(t, view.FIPS.MatchesMerchant)
	assert.True(t, *view.FIPS.MatchesMerchant)
	assert.Equal(t, "merchant and FIPS identities match", resp.Message)

	other := nostr.GeneratePrivateKey()
	_, _, err = identity.ProvisionFIPSKey(fipsPath, other, true)
	require.NoError(t, err)
	resp = s.handleIdentityCommand([]string{"status"}, nil)
	require.True(t, resp.Success, resp.Error)
	view = resp.Data.(identityStatusView)
	require.NotNil(t, view.FIPS.MatchesMerchant)
	assert.False(t, *view.FIPS.MatchesMerchant)
	assert.Equal(t, "merchant and FIPS identities differ", resp.Message)
}

func TestIdentityStatus_RejectsMissingConfigManager(t *testing.T) {
	s := &CLIServer{}
	resp := s.handleIdentityCommand([]string{"status"}, nil)
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "configuration manager")
}

func TestIdentityAdoptFIPS_ReplacesMerchantKeyAndBacksUp(t *testing.T) {
	s, fipsPath, _ := newIdentityTestServer(t)
	oldKey := merchantKey(t, s)
	fipsKey := nostr.GeneratePrivateKey()
	_, _, err := identity.ProvisionFIPSKey(fipsPath, fipsKey, false)
	require.NoError(t, err)

	resp := s.handleIdentityCommand([]string{"adopt-fips"}, nil)
	require.True(t, resp.Success, resp.Error)
	result, ok := resp.Data.(identityAdoptResult)
	require.True(t, ok)
	assert.NotEqual(t, result.OldNpub, result.NewNpub)
	assert.True(t, result.RestartRequired)
	require.NotEmpty(t, result.Backup)
	assert.Contains(t, result.Warning, "mnemonic")

	// The live config manager and the on-disk file both carry the fips key.
	got, err := s.configManager.GetOwnedIdentity("merchant")
	require.NoError(t, err)
	assert.Equal(t, fipsKey, got.PrivateKey)

	// The backup holds the previous merchant key.
	backupData, err := os.ReadFile(result.Backup)
	require.NoError(t, err)
	assert.Contains(t, string(backupData), oldKey)

	// The fips key file was not rewritten by the adopt path.
	stillFIPS, err := identity.ReadFIPSKey(fipsPath)
	require.NoError(t, err)
	assert.Equal(t, fipsKey, stillFIPS)
}

func TestIdentityAdoptFIPS_AlreadyMatchingIsNoOp(t *testing.T) {
	s, fipsPath, _ := newIdentityTestServer(t)
	merchant := merchantKey(t, s)
	_, _, err := identity.ProvisionFIPSKey(fipsPath, merchant, false)
	require.NoError(t, err)

	resp := s.handleIdentityCommand([]string{"adopt-fips"}, nil)
	require.True(t, resp.Success, resp.Error)
	result := resp.Data.(identityAdoptResult)
	assert.Empty(t, result.Backup)
	assert.Equal(t, result.OldNpub, result.NewNpub)
	assert.Contains(t, resp.Message, "nothing to do")
}

func TestIdentityAdoptFIPS_MissingKeyIsAnError(t *testing.T) {
	s, _, _ := newIdentityTestServer(t)
	resp := s.handleIdentityCommand([]string{"adopt-fips"}, nil)
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "cannot read")
}

func TestIdentityProvisionFIPS_WritesKeyAndIsIdempotent(t *testing.T) {
	s, fipsPath, _ := newIdentityTestServer(t)
	merchant := merchantKey(t, s)

	resp := s.handleIdentityCommand([]string{"provision-fips"}, nil)
	require.True(t, resp.Success, resp.Error)
	result := resp.Data.(identityProvisionResult)
	assert.Equal(t, fipsPath, result.Path)
	assert.True(t, result.RestartFIPSRequired)
	assert.Empty(t, result.Backup)

	got, err := identity.ReadFIPSKey(fipsPath)
	require.NoError(t, err)
	assert.Equal(t, merchant, got)
	assert.FileExists(t, filepath.Join(filepath.Dir(fipsPath), "fips.pub"))

	resp = s.handleIdentityCommand([]string{"provision-fips"}, nil)
	require.True(t, resp.Success, resp.Error)
	result = resp.Data.(identityProvisionResult)
	assert.False(t, result.RestartFIPSRequired)
	assert.Empty(t, result.Backup)
	assert.Contains(t, resp.Message, "nothing to do")
}

func TestIdentityProvisionFIPS_ForceReplacesDifferentKey(t *testing.T) {
	s, fipsPath, _ := newIdentityTestServer(t)
	merchant := merchantKey(t, s)
	other := nostr.GeneratePrivateKey()
	_, _, err := identity.ProvisionFIPSKey(fipsPath, other, false)
	require.NoError(t, err)

	resp := s.handleIdentityCommand([]string{"provision-fips"}, nil)
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "different key")

	// The same command through the socket carries the flag as a string.
	resp = s.handleIdentityCommand([]string{"provision-fips"}, map[string]string{"force": "true"})
	require.True(t, resp.Success, resp.Error)
	result := resp.Data.(identityProvisionResult)
	require.NotEmpty(t, result.Backup)

	got, err := identity.ReadFIPSKey(fipsPath)
	require.NoError(t, err)
	assert.Equal(t, merchant, got)
}

func TestIdentityCommand_UnknownSubcommand(t *testing.T) {
	s, _, _ := newIdentityTestServer(t)
	resp := s.handleIdentityCommand([]string{"wat"}, nil)
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "unknown identity subcommand")
}

func TestIdentityStatus_PathFlagOverridesEnvironment(t *testing.T) {
	s, envPath, dir := newIdentityTestServer(t)
	merchant := merchantKey(t, s)

	flagPath := filepath.Join(dir, "other.key")
	_, _, err := identity.ProvisionFIPSKey(flagPath, merchant, false)
	require.NoError(t, err)
	_ = envPath // the env path stays missing; the flag must win

	resp := s.handleIdentityCommand([]string{"status"}, map[string]string{"path": flagPath})
	require.True(t, resp.Success, resp.Error)
	view := resp.Data.(identityStatusView)
	assert.True(t, view.FIPS.Present)
	require.NotNil(t, view.FIPS.MatchesMerchant)
	assert.True(t, *view.FIPS.MatchesMerchant)
}

func TestBackupIdentities_PreservesContentAndPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "identities.json")
	require.NoError(t, os.WriteFile(path, []byte("original"), 0o600))

	backup, err := backupIdentities(path, time.Unix(0, 123))
	require.NoError(t, err)
	data, err := os.ReadFile(backup)
	require.NoError(t, err)
	assert.Equal(t, "original", string(data))
	info, err := os.Stat(backup)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
