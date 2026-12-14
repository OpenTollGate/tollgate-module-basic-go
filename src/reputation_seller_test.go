package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/seller"
	"github.com/nbd-wtf/go-nostr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSellerRequestFrom_HeadersAndTags(t *testing.T) {
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-TollGate-Token-Keys", "keyset")
	r.Header.Add("X-TollGate-Token", "aa:bb")
	r.Header.Add("X-TollGate-Token", "cc:dd")
	keyset, headers, ok := sellerRequestFrom(r, nil)
	assert.True(t, ok)
	assert.Equal(t, "keyset", keyset)
	assert.Equal(t, []string{"aa:bb", "cc:dd"}, headers)

	ev := &nostr.Event{Tags: nostr.Tags{
		{"token-keys", "keyset2"},
		{"token", "aa", "bb"},
		{"token", "cc", "dd"},
	}}
	keyset, headers, ok = sellerRequestFrom(nil, ev)
	assert.True(t, ok)
	assert.Equal(t, "keyset2", keyset)
	assert.Equal(t, []string{"aa:bb", "cc:dd"}, headers)

	_, _, ok = sellerRequestFrom(httptest.NewRequest("POST", "/", nil), &nostr.Event{})
	assert.False(t, ok)
}

func TestPrepareSellerRequest_NoSellerIsNoOp(t *testing.T) {
	oldSeller, oldReady := reputationSeller, reputationSellerReady.Load()
	reputationSeller = nil
	reputationSellerReady.Store(false)
	t.Cleanup(func() {
		reputationSeller = oldSeller
		reputationSellerReady.Store(oldReady)
	})

	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-TollGate-Token-Keys", "keyset")
	r.Header.Add("X-TollGate-Token", "aa:bb")
	prepared, err := prepareSellerRequest(r, nil, "cashuBtoken")
	require.NoError(t, err)
	assert.Nil(t, prepared)
}

func TestAttachSellerSignatures_AddsTagsAndResigns(t *testing.T) {
	dir := t.TempDir()
	cm, err := config_manager.NewConfigManager(
		filepath.Join(dir, "config.json"),
		filepath.Join(dir, "install.json"),
		filepath.Join(dir, "identities.json"),
	)
	require.NoError(t, err)
	store, err := seller.OpenStore(filepath.Join(dir, "seller.db"))
	require.NoError(t, err)
	defer store.Close()
	svc := seller.NewService(store)
	set, err := svc.EnsurePeriod(svc.CurrentPeriod())
	require.NoError(t, err)

	// One 10-sat token, as a real request would carry.
	key := set.Keys[1]
	blinded := make([]byte, exitproto.Size)
	blinded[0] = 1
	id := key.KeyID()
	keyset := set.KeySetID()
	headers := []string{hex.EncodeToString(id[:]) + ":" + base64.StdEncoding.EncodeToString(blinded)}
	req, err := svc.Prepare("purchase", keyset, headers, 10)
	require.NoError(t, err)
	prepared := &preparedSellerRequest{service: svc, purchaseKey: "purchase", request: req}

	merchant, err := cm.GetOwnedIdentity("merchant")
	require.NoError(t, err)
	ev := &nostr.Event{Kind: 1022, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"allotment", "60000"}}}
	require.NoError(t, ev.Sign(merchant.PrivateKey))
	w := httptest.NewRecorder()
	require.NoError(t, attachSellerSignatures(cm, prepared, ev, w))

	found := false
	for _, tag := range ev.Tags {
		if len(tag) == 3 && tag[0] == "token" {
			found = true
			assert.Equal(t, hex.EncodeToString(id[:]), tag[1])
			assert.Len(t, tag[2], 344) // base64 of a 256-byte signature
		}
	}
	assert.True(t, found, "no token tag")
	ok, err := ev.CheckSignature()
	require.NoError(t, err)
	assert.True(t, ok, "re-signed event must verify")
	assert.NotEmpty(t, w.Header().Values("X-TollGate-Token"))
}

func TestAttachSellerSignatures_NilIsNoOp(t *testing.T) {
	assert.NoError(t, attachSellerSignatures(nil, nil, nil, nil))
}

// TestInitReputationSeller_AdvertisesTokens is the integration test the
// advertisement unit test could not be: it calls the production initializer and
// never assigns merchant.ReputationTokens itself. The unit test in the merchant
// package set the hook by hand, which hid the fact that production never did.
func TestInitReputationSeller_AdvertisesTokens(t *testing.T) {
	oldSeller, oldReady, oldHook := reputationSeller, reputationSellerReady.Load(), merchant.ReputationTokens
	t.Cleanup(func() {
		reputationSeller = oldSeller
		reputationSellerReady.Store(oldReady)
		merchant.ReputationTokens = oldHook
	})
	t.Setenv("TOLLGATE_REPUTATION_SELLER", "1")
	t.Setenv("TOLLGATE_REPUTATION_RELAYS", "")

	initReputationSeller()
	require.NotNil(t, reputationSeller, "initReputationSeller did not create the service")
	require.Eventually(t, reputationSellerReady.Load, 60*time.Second, 100*time.Millisecond,
		"seller keys were not ready")
	require.NotNil(t, merchant.ReputationTokens,
		"production never installed the advertisement hook")

	period, keySet, ok := merchant.ReputationTokens()
	require.True(t, ok, "hook says the keys are not ready")
	require.NotZero(t, period)
	require.Len(t, keySet, 64)

	// The hook is the gate: while the keys are not ready the advertisement must
	// not claim TIP 11 (the router sells without tokens).
	reputationSellerReady.Store(false)
	_, _, ok = merchant.ReputationTokens()
	assert.False(t, ok, "hook advertised a key set before the keys were ready")
	reputationSellerReady.Store(true)

	dir := t.TempDir()
	cm, err := config_manager.NewConfigManager(
		filepath.Join(dir, "config.json"),
		filepath.Join(dir, "install.json"),
		filepath.Join(dir, "identities.json"),
	)
	require.NoError(t, err)
	tracker := merchant.NewMintHealthTracker(cm)
	ad, err := merchant.CreateAdvertisement(cm, tracker)
	require.NoError(t, err)

	var event nostr.Event
	require.NoError(t, json.Unmarshal([]byte(ad), &event))
	var tips, tokens bool
	for _, tag := range event.Tags {
		switch tag[0] {
		case "tips":
			for _, word := range tag[1:] {
				if word == "11" {
					tips = true
				}
			}
		case "tokens":
			tokens = len(tag) == 3 &&
				tag[1] == fmt.Sprintf("%d", period) &&
				tag[2] == keySet
		}
	}
	assert.True(t, tips, "advertisement does not list TIP 11 in tips: %v", event.Tags)
	assert.True(t, tokens, "advertisement does not carry the tokens tag: %v", event.Tags)
}
