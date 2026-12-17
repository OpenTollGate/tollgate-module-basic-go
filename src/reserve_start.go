package main

// Reporting balances, without ever letting a balance decide anything.
//
// `config_manager.MintConfig.MinBalance` is the floor and already means "the least this
// mint should hold" — no second threshold is invented here. The reporter reads the
// merchant's own balances on each call, so a drained wallet is visible immediately rather
// than at the next tick of a timer nobody watches.
//
// Nothing in this file can refuse a sale. That is the point of keeping it separate from
// startSaleGate: a low budget is a thing to report, and the zero-float bootstrap is
// exactly the state where the balance is zero and selling must still work.

import (
	"context"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/reserve"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
)

// reserveReportInterval bounds how often the operator's log carries balance alarms. It is
// a logging cadence, not an enforcement cadence: nothing is refused between reports.
const reserveReportInterval = 5 * time.Minute

// reserveReporter is the running reporter, kept so tests and a future dashboard can read
// the last observation. Nil when the reporter is not running.
var reserveReporter *reserve.WalletReporter

// installReserveReporter starts balance reporting for this merchant.
//
// It never returns an error: an alarm channel that can abort a boot would make a
// diagnostic into an outage, which is the exact inversion this whole programme exists to
// avoid.
func installReserveReporter(m merchant.MerchantInterface) {
	if m == nil {
		return
	}
	cfg := configManager.GetConfig()
	if cfg == nil {
		return
	}

	floors := make([]reserve.MintFloor, 0, len(cfg.AcceptedMints))
	for _, mint := range cfg.AcceptedMints {
		if mint.URL == "" {
			continue
		}
		floors = append(floors, reserve.MintFloor{Mint: mint.URL, Floor: mint.MinBalance})
	}

	reserveReporter = reserve.NewWalletReporter(balanceReader{m: m}, floors, time.Now)

	// First report synchronously, so a router that starts with an empty wallet says so at
	// boot rather than five minutes later.
	reportReserveOnce()

	go func() {
		t := time.NewTicker(reserveReportInterval)
		defer t.Stop()
		for range t.C {
			reportReserveOnce()
		}
	}()
}

// reportReserveOnce logs the current alarms. It is the only consumer, and it does nothing
// but write.
func reportReserveOnce() {
	if reserveReporter == nil {
		return
	}
	for _, alarm := range reserveReporter.Report(context.Background()) {
		mainLogger.WithFields(map[string]interface{}{
			"mint":    alarm.Mint,
			"level":   string(alarm.Level),
			"balance": alarm.Balance,
			"floor":   alarm.Floor,
		}).Warn("Mint balance is low: purchases at this mint may fail at the mint")
	}
	if !reserveReporter.Funded() {
		// Not an error and not a refusal: this is the bootstrap state, and it is worth
		// saying out loud so an operator does not mistake silence for a funded wallet.
		mainLogger.Info("No balance is held at any mint: this router is running zero-float (a customer's own token is still sellable)")
	}
}

// balanceReader adapts the merchant to the reserve's one-method source.
type balanceReader struct{ m merchant.MerchantInterface }

func (b balanceReader) GetAllMintBalances() map[string]uint64 {
	return b.m.GetAllMintBalances()
}

var _ = config_manager.MintConfig{}
