package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/seller"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/tollwallet"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/utils"
	"github.com/nbd-wtf/go-nostr"
	"github.com/sirupsen/logrus"
)

var (
	reputationSeller      *seller.Service
	reputationSellerReady atomic.Bool
)

// reputationSellerDBPath is the seller's key and signature database. It is
// separate from the local history and the wallet.
func reputationSellerDBPath() string {
	if dir := os.Getenv("TOLLGATE_TEST_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "reputation-seller.db")
	}
	return "/etc/tollgate/reputation-seller.db"
}

// initReputationSeller opens the seller database when the seller is enabled.
// Key generation is expensive (five 2048-bit RSA keys), so it runs in the
// background: the payment path sells without tokens until it is ready, never
// waits for it.
func initReputationSeller() {
	if os.Getenv("TOLLGATE_REPUTATION_SELLER") != "1" {
		return
	}
	store, err := seller.OpenStore(reputationSellerDBPath())
	if err != nil {
		mainLogger.WithError(err).Warn("reputation seller: disabled")
		return
	}
	svc := seller.NewService(store)
	reputationSeller = svc
	// Wire the advertisement's TIP-11 tag to the seller. The hook must be
	// installed here, not by a caller: GetAdvertisement is per-request, so the
	// tag appears as soon as the period keys are ready and stays absent (the
	// router sells without tokens) while they are not.
	merchant.ReputationTokens = func() (uint64, string, bool) {
		if !reputationSellerReady.Load() {
			return 0, "", false
		}
		period := svc.CurrentPeriod()
		keySet, ok := svc.KeySetID(period)
		return period, keySet, ok
	}
	go func() {
		period := svc.CurrentPeriod()
		if _, err := svc.EnsurePeriod(period); err != nil {
			mainLogger.WithError(err).Error("reputation seller: cannot make the period keys; selling without tokens")
			return
		}
		reputationSellerReady.Store(true)
		mainLogger.WithFields(logrus.Fields{"period": period, "path": reputationSellerDBPath()}).
			Info("reputation seller: period keys ready")
		// Make the next period's keys ahead of the boundary, so a buyer never
		// has to fall back to an old key set.
		if _, err := svc.EnsurePeriod(period + 1); err != nil {
			mainLogger.WithError(err).Warn("reputation seller: cannot make the next period's keys yet")
		}
		startReputationPublisher(svc)
	}()
}

// startReputationPublisher runs the hourly certificate/publisher loop when
// relays are configured. Publishing is opt-in: no relays, no timer.
func startReputationPublisher(svc *seller.Service) {
	relays := strings.Split(os.Getenv("TOLLGATE_REPUTATION_RELAYS"), ",")
	var clean []string
	for _, relay := range relays {
		if relay = strings.TrimSpace(relay); relay != "" {
			clean = append(clean, relay)
		}
	}
	if len(clean) == 0 {
		return
	}
	merchant, err := configManager.GetOwnedIdentity("merchant")
	if err != nil {
		mainLogger.WithError(err).Warn("reputation publisher: no merchant identity")
		return
	}
	interval := time.Hour
	if raw := os.Getenv("TOLLGATE_REPUTATION_PUBLISH_SECONDS"); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
			interval = time.Duration(seconds) * time.Second
		}
	}
	pub := seller.Publisher{
		Service:      svc,
		MerchantPriv: merchant.PrivateKey,
		Relays:       clean,
		Logger:       mainLogger.Infof,
	}
	go pub.RunLoop(context.Background(), interval)
	mainLogger.WithFields(logrus.Fields{"relays": clean, "interval": interval}).
		Info("reputation publisher: certificate/stamp loop started")
}

type preparedSellerRequest struct {
	service     *seller.Service
	purchaseKey string
	request     *seller.Request
}

// sellerRequestFrom reads the optional token request. Over HTTP the TIP-11
// headers carry it; over a kind-21000 payment event the same fields are tags,
// which is what the current API accepts.
func sellerRequestFrom(r *http.Request, ev *nostr.Event) (keyset string, headers []string, ok bool) {
	if r != nil {
		keyset = strings.TrimSpace(r.Header.Get("X-TollGate-Token-Keys"))
		headers = r.Header.Values("X-TollGate-Token")
		if keyset != "" || len(headers) > 0 {
			return keyset, headers, true
		}
	}
	if ev == nil {
		return "", nil, false
	}
	for _, tag := range ev.Tags {
		switch {
		case len(tag) >= 2 && tag[0] == "token-keys":
			keyset = strings.TrimSpace(tag[1])
		case len(tag) == 3 && tag[0] == "token":
			headers = append(headers, tag[1]+":"+tag[2])
		}
	}
	return keyset, headers, keyset != "" || len(headers) > 0
}

// prepareSellerRequest validates the request before the token is redeemed. A
// malformed request is refused with an error; an unavailable seller (keys not
// made yet) is not, and the purchase proceeds without tokens.
func prepareSellerRequest(r *http.Request, ev *nostr.Event, cashuToken string) (*preparedSellerRequest, error) {
	keyset, headers, ok := sellerRequestFrom(r, ev)
	if !ok {
		return nil, nil
	}
	if reputationSeller == nil || !reputationSellerReady.Load() {
		mainLogger.Warn("reputation seller: token request seen before the keys are ready; selling without tokens")
		return nil, nil
	}
	if len(headers) == 0 {
		return nil, fmt.Errorf("token request names a key set but no blinded messages")
	}
	purchaseKey := utils.TokenFingerprint(cashuToken)
	if purchaseKey == "" && ev != nil {
		purchaseKey = ev.ID
	}
	if purchaseKey == "" {
		return nil, fmt.Errorf("token request has no purchase key")
	}
	token, err := tollwallet.DecodeToken(cashuToken)
	if err != nil {
		return nil, fmt.Errorf("cannot read the token's amount for the receipt: %w", err)
	}
	paid := token.Amount()
	token.Close()
	req, err := reputationSeller.Prepare(purchaseKey, keyset, headers, paid)
	if err != nil {
		return nil, err
	}
	return &preparedSellerRequest{service: reputationSeller, purchaseKey: purchaseKey, request: req}, nil
}

// attachSellerSignatures signs a prepared request after the purchase settled
// and adds the signatures to the kind-1022 event. The event is re-signed with
// the merchant key because the signature covers the tags. A failure here is
// logged and leaves the session valid: signing is a side effect of a settled
// purchase, not part of the money path.
func attachSellerSignatures(cm *config_manager.ConfigManager, prepared *preparedSellerRequest, sessionEvent *nostr.Event, w http.ResponseWriter) error {
	if prepared == nil || prepared.service == nil || prepared.request == nil || sessionEvent == nil {
		return nil
	}
	signatures, err := prepared.service.Sign(prepared.purchaseKey, prepared.request)
	if err != nil {
		mainLogger.WithError(err).Warn("reputation seller: cannot sign the purchase's tokens")
		return err
	}
	if cm == nil {
		return fmt.Errorf("reputation seller: no config manager to re-sign the session")
	}
	ids := cm.GetIdentities()
	if ids == nil {
		return fmt.Errorf("reputation seller: identities config is nil")
	}
	merchant, err := ids.GetOwnedIdentity("merchant")
	if err != nil {
		return fmt.Errorf("reputation seller: merchant identity: %w", err)
	}
	oldTags, oldID, oldSig := sessionEvent.Tags, sessionEvent.ID, sessionEvent.Sig
	tags := append(nostr.Tags(nil), oldTags...)
	for _, sig := range signatures {
		tags = append(tags, nostr.Tag{"token", hex.EncodeToString(sig.KeyID[:]), base64.StdEncoding.EncodeToString(sig.Signature)})
	}
	sessionEvent.Tags = tags
	if err := sessionEvent.Sign(merchant.PrivateKey); err != nil {
		sessionEvent.Tags, sessionEvent.ID, sessionEvent.Sig = oldTags, oldID, oldSig
		return fmt.Errorf("reputation seller: cannot re-sign the session event: %w", err)
	}
	if w != nil {
		for _, sig := range signatures {
			w.Header().Add("X-TollGate-Token", hex.EncodeToString(sig.KeyID[:])+":"+base64.StdEncoding.EncodeToString(sig.Signature))
		}
	}
	return nil
}
