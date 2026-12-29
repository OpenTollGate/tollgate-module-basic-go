package main

import (
	"fmt"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/radiusserver"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/utils"
)

// The opt-in RADIUS responder's production wiring (plan item B5).
//
// The decision path lives in src/radiusserver; this file only maps the
// module's config onto it and supplies the two seams that package deliberately
// does not own: redemption (the wallet) and session grants (the merchant).
//
// Decision D5 governs the whole file: radius.enabled=false is the default and
// opens no port, and a RADIUS startup failure is logged, never fatal — an
// optional responder must not take the money path down with it.

// radiusServer is the running responder, or nil when RADIUS is disabled. It is
// set once during boot and read by shutdown.
var radiusServer *radiusserver.Server

// radiusLedgerPath is where RADIUS accounting entries are appended. A variable
// so the off-router test build can point it at a temp dir, the same pattern as
// apiListenAddr.
var radiusLedgerPath = "/var/lib/tollgate/radius-ledger.jsonl"

// radiusMerchant is the narrow seam the responder needs from the merchant. It
// is deliberately NOT part of merchant.MerchantInterface: only the full
// merchant can redeem and grant, and a type assertion keeps the starting and
// degraded placeholders out of the money path — they simply do not satisfy it,
// so a RADIUS request that arrives before the wallet is loaded gets an error
// (and therefore an Access-Reject) instead of a phantom grant.
type radiusMerchant interface {
	RedeemRadiusToken(token string) (uint64, error)
	GrantRadiusCredit(macAddress, mintURL, tokenUnit, reference string, tokenAmount uint64) (*merchant.RadiusGrantResult, error)
}

// radiusAuthSeam adapts the merchant provider to radiusserver's Redeemer and
// Granter. The merchant is resolved per call, so a degraded -> full upgrade is
// picked up without restarting the listener.
type radiusAuthSeam struct{ provider merchant.MerchantProvider }

func (s radiusAuthSeam) current() (radiusMerchant, error) {
	if s.provider == nil {
		return nil, fmt.Errorf("radius: no merchant provider is installed")
	}
	m, ok := s.provider.GetMerchant().(radiusMerchant)
	if !ok {
		return nil, fmt.Errorf("radius: the merchant is not ready to settle RADIUS sessions")
	}
	return m, nil
}

func (s radiusAuthSeam) Receive(token string) (uint64, error) {
	m, err := s.current()
	if err != nil {
		return 0, err
	}
	return m.RedeemRadiusToken(token)
}

func (s radiusAuthSeam) GrantRadiusCredit(req radiusserver.GrantRequest) (radiusserver.GrantResult, error) {
	m, err := s.current()
	if err != nil {
		return radiusserver.GrantResult{}, err
	}
	granted, err := m.GrantRadiusCredit(req.MAC, req.MintURL, req.Unit, req.Reference, req.Amount)
	if err != nil {
		return radiusserver.GrantResult{}, err
	}
	result := radiusserver.GrantResult{PaidThroughUnix: granted.PaidThroughUnix}
	if granted.Session != nil {
		result.Metric = granted.Session.Metric
	}
	return result, nil
}

// startRadiusServer builds and binds the responder. A disabled config returns
// (nil, nil) — no socket, no error. The secrets file, the mint allowlist and
// the ledger are all opened before the socket is bound, so a misconfiguration
// surfaces as one startup error rather than a listener that answers nothing.
func startRadiusServer(cfg config_manager.RadiusConfig, provider merchant.MerchantProvider, ledgerPath, mintPattern string) (*radiusserver.Server, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	secrets, err := radiusserver.LoadSecrets(cfg.SecretsFile)
	if err != nil {
		return nil, err
	}
	// The mint allowlist is the test-mint pattern by default and is never
	// widened here (plan security rules, tollgate-auth #25).
	mints, err := radiusserver.NewMintPolicy(mintPattern)
	if err != nil {
		return nil, err
	}
	ledger, err := radiusserver.OpenJSONLLedger(ledgerPath)
	if err != nil {
		return nil, err
	}
	seam := radiusAuthSeam{provider: provider}
	return radiusserver.Start(radiusserver.Config{
		Enabled:     true,
		Listen:      cfg.Listen,
		Mode:        cfg.Mode,
		SessionUnit: cfg.SessionUnit,
	}, radiusserver.Deps{
		Auth: &radiusserver.Authenticator{
			Redeemer:    seam,
			Granter:     seam,
			Mints:       mints,
			Fingerprint: utils.TokenFingerprint,
		},
		Accounting: &radiusserver.AccountingHandler{Sink: ledger},
		Secrets:    secrets,
		Limiter:    radiusserver.NewLimiter(0, 0, 0),
		// The listener logs only source addresses and drop reasons, never a
		// token or a secret.
		Logf: mainLogger.Printf,
	})
}

// maybeStartRadiusServer is the startup-gate hook. With radius.enabled=false
// (the default) it returns without opening a port.
func maybeStartRadiusServer(cfg config_manager.RadiusConfig) {
	if !cfg.Enabled {
		return
	}
	srv, err := startRadiusServer(cfg, merchantProvider.inner, radiusLedgerPath, "")
	if err != nil {
		mainLogger.WithError(err).Error("RADIUS is enabled but the responder could not start; continuing without RADIUS")
		return
	}
	radiusServer = srv
	go srv.ServeLogged()
	mainLogger.WithField("addr", srv.Addr().String()).Info("Opt-in RADIUS responder is listening")
}
