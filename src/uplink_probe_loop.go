package main

// The probe loop: the only thing that can allow a sale through the gate.
//
// The gate starts denying and only an Evaluate can change that, so a gate with
// no loop behind it refuses everything. This runs the path-bound probe on an
// interval and evaluates the result into the gate, including the failure: a
// probe that errors or times out must produce evidence that says so, because
// "no answer" is a measurement of the path and not an absence of one.

import (
	"context"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/uplink"
)

// probeInterval is how often the path is re-measured. It must be well inside
// the evidence's own validity, or the gate would deny between probes on a path
// that is actually fine.
const probeInterval = 30 * time.Second

// evidenceValidity is how long one probe result is trusted. It is deliberately
// longer than the interval so a single missed probe does not refuse sales, and
// short enough that a path which died is noticed within about a minute.
const evidenceValidity = 90 * time.Second

// runProbeLoop measures the path until ctx is done, evaluating each result into
// g. It returns when ctx is cancelled.
//
// The first probe runs immediately rather than after one interval: a router
// that just armed enforce should not refuse sales for thirty seconds while
// waiting for its first measurement.
func runProbeLoop(ctx context.Context, g *uplink.Gate, probe uplink.ProbeConfig, required uplink.Required) {
	runProbeLoopEvery(ctx, g, probe, required, probeInterval, evidenceValidity)
}

// runProbeLoopEvery is runProbeLoop with the timing exposed, so the loop can be
// exercised without waiting out a production interval.
func runProbeLoopEvery(ctx context.Context, g *uplink.Gate, probe uplink.ProbeConfig, required uplink.Required, interval, validity time.Duration) {
	if g == nil {
		return
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()

	measure := func() {
		// A probe with no deadline could hang the loop and freeze the
		// evidence; bound it so the gate keeps being refreshed.
		pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()

		ev := probe.Run(pctx)
		// Validity is carried per-measurement: a snapshot-level field would
		// let a stale probe be kept alive by a fresh snapshot.
		if ev.ValidForMS == 0 {
			ev.ValidForMS = validity.Milliseconds()
		}
		verdict := g.Evaluate(uplink.Snapshot{
			SchemaVersion: uplink.SchemaVersion,
			PathID:        "default-route",
			WrittenAt:     time.Now(),
			Evidence:      []uplink.Evidence{ev},
		}, required)

		if verdict.Allowed {
			// Log at Info, not Debug: "the router is selling because its path
			// measured fine" is exactly what an operator needs when a sale is
			// refused elsewhere, and a silent allow makes the gate look dead.
			mainLogger.Infof("uplink probe: path carrying (%d bytes)", ev.Bytes)
			return
		}
		// Log denials loudly: this is the router declining to sell, and an
		// operator needs to see why without turning on debug logging.
		mainLogger.Warnf("uplink probe: not carrying (%s): %s", ev.Outcome, verdict.Explanation)
	}

	measure()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			measure()
		}
	}
}
