package cli

import (
	"path/filepath"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/seller"
	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sellerCLIServer(t *testing.T) *CLIServer {
	t.Helper()
	dir := t.TempDir()
	cm, err := config_manager.NewConfigManager(
		filepath.Join(dir, "config.json"),
		filepath.Join(dir, "install.json"),
		filepath.Join(dir, "identities.json"),
	)
	require.NoError(t, err)
	store, err := seller.OpenStore(filepath.Join(dir, "seller.db"))
	require.NoError(t, err)
	t.Cleanup(func() { store.Close() })
	return &CLIServer{configManager: cm, seller: seller.NewService(store)}
}

func TestReputationCommand_NoSeller(t *testing.T) {
	resp := (&CLIServer{}).handleReputationCommand([]string{"keys"}, nil)
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "not enabled")
}

func TestReputationCommand_Keys(t *testing.T) {
	s := sellerCLIServer(t)
	resp := s.handleReputationCommand([]string{"keys"}, nil)
	require.True(t, resp.Success, resp.Error)
	view := resp.Data.(reputationSellerView)
	assert.NotZero(t, view.Period)
	assert.Len(t, view.KeySet, 64)
	assert.Equal(t, len(exitproto.Denominations), view.Keys)
}

func TestReputationCommand_Certificate(t *testing.T) {
	s := sellerCLIServer(t)
	resp := s.handleReputationCommand([]string{"certificate"}, nil)
	require.True(t, resp.Success, resp.Error)
	data := resp.Data.(map[string]any)
	ev, ok := data["event"].(*nostr.Event)
	require.True(t, ok)
	assert.Equal(t, 30078, ev.Kind)
	ok, err := ev.CheckSignature()
	require.NoError(t, err)
	assert.True(t, ok)

	cert, err := exitproto.ReadCertificate(ev)
	require.NoError(t, err)
	assert.Equal(t, exitproto.Made(cert.Period), cert.CreatedAt)
	require.Len(t, cert.Keys, len(exitproto.Denominations))
}
