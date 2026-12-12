package main

import (
	"context"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/mptcp_bonding"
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
	applier := &mptcp_bonding.FileApplier{
		StatePath: cfg.StatePath,
		Command:   cfg.ApplyCommand,
	}
	rehomer := mptcp_bonding.NewRehomer(
		cfg,
		prober,
		mptcp_bonding.StaticCredentials{},
		applier,
		logrusBondLogger{mainLogger},
	)

	ctx := context.Background()
	interval := time.Duration(cfg.ProbeInterval) * time.Second
	go func() {
		if err := rehomer.Start(ctx); err != nil {
			mainLogger.WithError(err).Error("bond rehome initial start failed; the loop will retry")
		}
		rehomer.Run(ctx, interval)
	}()
	mainLogger.WithField("peers", len(cfg.EffectivePeers())).Info("bond rehomer started")
}
