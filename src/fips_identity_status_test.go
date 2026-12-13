package main

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/identity"
	"github.com/nbd-wtf/go-nostr"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newFIPSStatusConfigManager(t *testing.T) (*config_manager.ConfigManager, string) {
	t.Helper()
	dir := t.TempDir()
	cm, err := config_manager.NewConfigManager(
		filepath.Join(dir, "config.json"),
		filepath.Join(dir, "install.json"),
		filepath.Join(dir, "identities.json"),
	)
	require.NoError(t, err)
	keyPath := filepath.Join(dir, "fips.key")
	t.Setenv("TOLLGATE_FIPS_KEY_PATH", keyPath)
	return cm, keyPath
}

func captureMainLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := logrus.StandardLogger().Out
	logrus.SetOutput(&buf)
	t.Cleanup(func() { logrus.SetOutput(old) })
	return &buf
}

func TestLogFIPSIdentityStatus_MissingKeyIsSilent(t *testing.T) {
	cm, _ := newFIPSStatusConfigManager(t)
	buf := captureMainLog(t)

	logFIPSIdentityStatus(cm)
	assert.Empty(t, buf.String(), "no fips key means nothing to report")
}

func TestLogFIPSIdentityStatus_MismatchWarns(t *testing.T) {
	cm, keyPath := newFIPSStatusConfigManager(t)
	_, _, err := identity.ProvisionFIPSKey(keyPath, nostr.GeneratePrivateKey(), false)
	require.NoError(t, err)
	buf := captureMainLog(t)

	logFIPSIdentityStatus(cm)
	assert.Contains(t, buf.String(), "merchant npub and fips npub differ")
	assert.Contains(t, buf.String(), "adopt-fips")
}

func TestLogFIPSIdentityStatus_MatchIsInfo(t *testing.T) {
	cm, keyPath := newFIPSStatusConfigManager(t)
	merchant, err := cm.GetOwnedIdentity("merchant")
	require.NoError(t, err)
	_, _, err = identity.ProvisionFIPSKey(keyPath, merchant.PrivateKey, false)
	require.NoError(t, err)
	buf := captureMainLog(t)

	logFIPSIdentityStatus(cm)
	assert.Contains(t, buf.String(), "merchant and fips keys match")
}
