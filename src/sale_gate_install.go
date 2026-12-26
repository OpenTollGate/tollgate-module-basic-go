package main

// installSaleGate attaches the uplink gate to a merchant that is about to become
// live, if and only if the operator asked for it.
//
// Called from installMerchant, which is the one place a real merchant is
// installed. Both the startup path and the degraded→full upgrade path go
// through it, so a router that starts degraded still gets its gate when the
// wallet comes up.

import (
	"context"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
)

// saleGate is the process-wide gate the probe loop evaluates into and the
// merchant refuses from. Nil when the operator has not opted in.
//
// It holds no evidence of its own: it starts denying (a Gate that was never
// evaluated denies) and only an Evaluate from a path-bound probe can allow a
// sale. That is the fail-closed direction: forgetting to measure refuses
// rather than permits.
var saleGate *uplink.Gate

// ProbeConfigFor builds the probe the gate is driven by, from config.
//
// A zero-value probe measures nothing and always returns Unknown, so a
// configured mode with no URL would leave the gate denying forever. Callers
// must check Configured() before arming enforce.
func ProbeConfigFor(probeURL string, expectBytes int64, expectBody string) uplink.ProbeConfig {
	return uplink.ProbeConfig{
		ProbeURL:     probeURL,
		ExpectBytes:  expectBytes,
		ExpectBody:   expectBody,
		RequireBound: false, // this process's own route is the path we sell
	}
}

// probeConfigured reports whether a probe was configured at all.
func probeConfigured(p uplink.ProbeConfig) bool { return p.ProbeURL != "" }

// installedGate returns the process-wide sale gate, or nil when the operator
// has not opted in.
func installedGate() *uplink.Gate { return saleGate }

// installSaleGate reads the mode and installs the gate on m.
//
// m is nil-checked by type assertion rather than a nil comparison on the
// interface, because a nil *Merchant inside a non-nil MerchantInterface is the
// bug that makes this kind of wiring panic in the field.
func installSaleGate(m merchant.MerchantInterface) {
	mode, known := uplinkGateMode(configManager.GetConfig().UplinkGate)
	if !known {
		mainLogger.Errorf("uplink_gate=%q is not one of off/observe/enforce; treating it as off",
			configManager.GetConfig().UplinkGate)
	}
	probe := ProbeConfigFor(
		configManager.GetConfig().UplinkGateProbeURL,
		configManager.GetConfig().UplinkGateProbeBytes,
		configManager.GetConfig().UplinkGateProbeBody,
	)
	if mode == "off" {
		saleGate = nil
		mainLogger.Info("uplink sale gate: off (no path measurement; sales behave as before)")
		return
	}

	saleGate = uplink.NewGate(time.Now)

	// An armed gate with no probe would deny every sale forever: the gate
	// starts denying and only a measurement can allow. Refusing to arm is the
	// only safe answer — the alternative is a router that silently stops
	// selling and looks broken. Configuring enforce without a probe is a
	// configuration error, so say so and stay off.
	if mode == "enforce" && !probeConfigured(probe) {
		mainLogger.Errorf("uplink sale gate: enforce requires a probe URL; no uplink_gate.probe_url configured — staying off, sales behave as before")
		saleGate = nil
		return
	}

	// Required must name the evidence the probe actually produces. Requiring a
	// name nothing emits is a silent fail-closed loop that refuses every sale,
	// so the name comes from the probe package rather than a literal here.
	required := uplink.Required{uplink.ProbeEvidenceName}

	// The merchant exposes the setter through its own concrete type: the
	// interface MerchantInterface deliberately does not carry it, so that a
	// caller cannot install policy on a placeholder.
	setter, ok := m.(interface{ SetSaleAdmission(merchant.SaleAdmission) })
	if !ok {
		mainLogger.Errorf("uplink sale gate: %T cannot take a sale admission; sales are not gated", m)
		saleGate = nil
		return
	}

	admission := gateFor(mode, saleGate, func(allowed bool, reason string) {
		if allowed {
			mainLogger.Debug("uplink sale gate (observe): would allow the sale")
			return
		}
		mainLogger.Warnf("uplink sale gate (observe): would refuse the sale: %s", reason)
	})
	if admission == nil {
		saleGate = nil
		return
	}
	sa, ok := admission.(merchant.SaleAdmission)
	if !ok {
		mainLogger.Errorf("uplink sale gate: %T does not satisfy merchant.SaleAdmission", admission)
		saleGate = nil
		return
	}
	setter.SetSaleAdmission(sa)

	if mode == "enforce" {
		// Say plainly what this means, because it is the difference between a
		// router that sells and one that does not: until a probe evaluates the
		// gate, every sale is refused.
		mainLogger.Info("uplink sale gate: enforce — new sales are refused until a path probe reports carrying")
		go runProbeLoop(context.Background(), saleGate, probe, required)
		return
	}
	mainLogger.Info("uplink sale gate: observe — decisions are logged, sales are not refused")
	go runProbeLoop(context.Background(), saleGate, probe, required)
}
