package main

import (
	"context"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/mptcp_bonding"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/upstream_session_manager"
)

// startBondRehomer starts the peer selection/probe loop when the bond is
// enabled with peers.
//
// The rehomer is deliberately separate from applyBondConfig: the latter keeps
// the kernel endpoint set in step with the uplinks, while this loop decides
// WHICH de-aggregation peer the transport should use. The transport lifecycle
// itself stays external and is driven through the Applier seam.
func startBondRehomer() {
	cfg, err := mptcp_bonding.LoadConfig(bondConfigJSON())
	if err != nil {
		mainLogger.WithError(err).Error("bond rehome config invalid; rehomer not started")
		return
	}
	if cfg == nil || !cfg.Enabled {
		return
	}

	var prober mptcp_bonding.Prober = mptcp_bonding.TCPProber{}
	if cfg.ProbeCommand != "" {
		prober = mptcp_bonding.CommandProber{Command: cfg.ProbeCommand}
	}
	// The default transport is the module's built-in Shadowsocks-over-MPTCP
	// proxy (SOCKS + TPROXY listeners, SetMultipathTCP dialer; supports both
	// classic password and OMR base64-key credentials). An operator who runs a
	// different MPTCP proxy can set apply_command, which keeps the
	// external-applier seam.
	var applier mptcp_bonding.TransportApplier
	if cfg.ApplyCommand != "" {
		applier = &mptcp_bonding.FileApplier{
			StatePath: cfg.StatePath,
			Command:   cfg.ApplyCommand,
		}
	} else {
		ss := mptcp_bonding.NewShadowsocksApplier(cfg)
		if cfg.StatePath != "" {
			ss.StatePath = cfg.StatePath
		}
		applier = ss
	}
	// Paid peers buy a session with Cashu and receive an ephemeral
	// Shadowsocks password; seed peers keep their configured credential. The
	// routing source lets one deployment mix both.
	creds := &mptcp_bonding.RoutingCredentials{
		Paid: &mptcp_bonding.SessionCredentialSource{
			CreateToken: func(ctx context.Context, mint string, amount uint64) (string, error) {
				return merchantProvider.inner.GetMerchant().CreatePaymentTokenWithOverpayment(mint, amount, 10000, 100)
			},
			RecoverToken: func(token, mint string, cause error) {
				upstream_session_manager.RecoverFailedPaymentToken(
					merchantProvider.inner.GetMerchant(), token, mint, cause)
			},
			Logger: logrusBondLogger{mainLogger},
		},
		Static: mptcp_bonding.StaticCredentials{},
	}
	rehomer := mptcp_bonding.NewRehomer(
		cfg,
		prober,
		creds,
		applier,
		logrusBondLogger{mainLogger},
	)
	ctx := context.Background()

	registry := mptcp_bonding.NewRegistry(
		cfg.EffectivePeers(),
		time.Duration(cfg.MaxPeerAge)*time.Second,
	)
	rehomer.SetPeerProvider(registry)
	go startBondDiscovery(ctx, cfg, registry)
	interval := time.Duration(cfg.ProbeInterval) * time.Second
	go func() {
		if err := rehomer.Start(ctx); err != nil {
			mainLogger.WithError(err).Error("bond rehome initial start failed; the loop will retry")
		}
		rehomer.Run(ctx, interval)
	}()
	mainLogger.WithField("peers", len(cfg.EffectivePeers())).Info("bond rehomer started")
}
