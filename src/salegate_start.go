package main

// Starting the sale gate.
//
// This is the call site the whole chain was missing: without it the merchant asks a
// gate that was never installed, and (because the gate fails closed) every purchase
// is refused. With it, and with `sale_gate_enforce` on, the merchant's answer comes
// from this router's own measurement of the customer path.
//
// Three decisions are made here rather than in the packages, because they are
// deployment policy and not enforcement:
//
//  1. The gate is installed ONLY when `sale_gate_enforce` is on. A router carrying
//     this code but no evidence producer would otherwise refuse every sale, turning a
//     missing file into an outage. With the flag off, nothing is installed and
//     `merchant.saleAllowed` never runs.
//  2. Missing configuration is fatal, not defaulted. No relays or no evidence path
//     cannot be papered over: a seller that cannot be found or cannot measure is not
//     selling, and a silent default would hide that.
//  3. Nothing here evaluates the gate. `Gate.Evaluate` runs when the merchant asks,
//     so the answer is current at the moment of the purchase instead of on a timer
//     whose last tick may be minutes old.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/salesgate"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
	"github.com/nbd-wtf/go-nostr"
)

// defaultUplinkEvidencePath is where the UPLINK-01 envelope is read from when the
// config does not name a path. It lives beside the native client's own run files so
// a producer has an obvious place to write.
const defaultUplinkEvidencePath = "/run/fips-exit-client/uplink.json"

// saleGateMaxAge bounds how long the merchant's cached answer may be reused. It is a
// floor under freshness, not a replacement for the envelope's own `valid_for_ms`: a
// cached "sell" older than this is re-asked even if the envelope claims to be valid.
const saleGateMaxAge = 5 * time.Second

// installSaleGateFromConfig is the boot-sequence entry point: it reads the live
// config and the merchant's own advertisement and signing identity, and installs the
// gate when enforcement is on.
//
// The signing key comes from the merchant's identity store rather than a new config
// field: a deletion must be signed by the key that signed the advertisement, and the
// merchant already owns that key.
func installSaleGateFromConfig(m merchant.MerchantInterface) error {
	if m == nil {
		return fmt.Errorf("no merchant")
	}
	cfg := configManager.GetConfig()
	if cfg == nil || !cfg.SaleGateEnforce {
		return nil
	}
	identities := configManager.GetIdentities()
	if identities == nil {
		return fmt.Errorf("sale_gate_enforce is on but the identities store is unavailable")
	}
	merchantIdentity, err := identities.GetOwnedIdentity("merchant")
	if err != nil {
		return fmt.Errorf("sale_gate_enforce is on but the merchant identity is missing: %w", err)
	}
	installed, err := startSaleGate(cfg, m.GetAdvertisement, merchantIdentity.PrivateKey)
	if err != nil {
		return err
	}
	if !installed {
		return fmt.Errorf("sale_gate_enforce is on but no gate was installed")
	}
	return nil
}

// startSaleGate installs the merchant's sale gate from configuration.
//
// It returns (installed=false, nil) when enforcement is off, which is the normal case
// for a router that carries this code and has no evidence producer.
func startSaleGate(cfg *config_manager.Config, advertisement func() string, signingKey string) (bool, error) {
	if cfg == nil {
		return false, nil
	}
	if !cfg.SaleGateEnforce {
		mainLogger.Info("Sale gate is off (sale_gate_enforce=false): purchases are not gated by uplink evidence on this router")
		return false, nil
	}

	path := cfg.UplinkEvidencePath
	if path == "" {
		path = defaultUplinkEvidencePath
	}
	relays := splitRelays(cfg.SaleGateRelays)
	if len(relays) == 0 {
		return false, fmt.Errorf("sale_gate_enforce is on but sale_gate_relays is empty: this router would sell without being findable")
	}
	if signingKey == "" {
		return false, fmt.Errorf("sale_gate_enforce is on but no merchant signing key is available for the offer")
	}
	if advertisement == nil {
		return false, fmt.Errorf("sale_gate_enforce is on but the merchant exposes no advertisement")
	}

	policy, err := uplink.NewPolicy(uplink.Policy{
		Source:         uplink.FileEvidenceSource{Path: path},
		ExpectedPathID: cfg.PaidBridge,
		// No expected boot id or config generation: those identify a producer this
		// router does not supervise. The envelope's own freshness window is the
		// control, and an envelope from a previous producer lifetime fails it.
		RequireEntitlement: true,
		// The entitlement adapter is not implemented against an authority yet, so this
		// is where a real deployment must plug one in. Until then the policy denies
		// entitled sales rather than assuming them: see salesgate's README.
		CheckEntitlement: func(context.Context, uplink.Envelope, time.Time) error {
			return fmt.Errorf("no entitlement authority is configured on this router")
		},
	})
	if err != nil {
		return false, fmt.Errorf("build uplink policy: %w", err)
	}

	wired, err := salesgate.Build(context.Background(), salesgate.MerchantWiring{
		Advertisement: advertisement,
		Relays:        relays,
		SigningKey:    signingKey,
		Policy:        salesgate.FromUplink(policy),
		Pool:          nostr.NewSimplePool(context.Background()),
	})
	if err != nil {
		return false, fmt.Errorf("build sale gate: %w", err)
	}

	adapter := &salesgate.MerchantGateAdapter{Gate: wired.Gate, Every: saleGateMaxAge}
	if err := merchant.InstallSaleGate(adapter); err != nil {
		return false, fmt.Errorf("install sale gate: %w", err)
	}

	for _, gap := range salesgate.Unwired(true) {
		mainLogger.WithField("gap", gap).Warn("Sale gate installed, but this part of the chain is still unwired")
	}
	mainLogger.WithFields(map[string]interface{}{
		"evidence_path": path,
		"relays":        relays,
	}).Info("Sale gate installed: new paid sales depend on this router's own customer-path evidence")
	return true, nil
}

// splitRelays trims a comma-separated relay list and drops empties, so a trailing
// comma is not a relay.
func splitRelays(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
