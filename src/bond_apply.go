package main

import (
	"context"
	"fmt"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/mptcp_bonding"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/upstream_detector"
	"github.com/sirupsen/logrus"
)

// bondLogger is the slice of the logger this path needs. Declaring it here
// (rather than taking *logrus.Entry) is what makes the disable path testable
// without a real logger, which is where #974's flush went unverified.
type bondLogger interface {
	WithError(error) bondLogger
	Info(...interface{})
	Infof(string, ...interface{})
	Warn(...interface{})
	Warnf(string, ...interface{})
	Error(...interface{})
	Errorf(string, ...interface{})
}

// bondApplier runs a rendered shell script. Injected so tests can assert WHICH
// script each branch runs without touching the kernel.
type bondApplier func(name string, arg ...string) error

// applyBondConfig performs the MPTCP bond decision at boot and reports it.
//
// It is a named function, called by initUpstreamDetector, so the branch that
// #974 is about — a clean disable must FLUSH the endpoints a previous enabled
// boot left behind — is reachable from a test. Before this, FlushScript was
// only called from here and only tested for its text, so deleting the call left
// the suite green.
//
// Three outcomes:
//
//   - malformed section: change nothing. The bond is optional and a router that
//     boots without it still serves customers, so this must not be fatal — but
//     it is logged loudly so the misconfiguration is not invisible.
//   - enabled: register the reconciler and reconcile what is already up. The
//     detector only reports CHANGES, so without the initial reconcile an uplink
//     that came up before the daemon started would never be registered.
//   - disabled (section absent, or enabled=false): flush. Idempotent, and a
//     no-op on a kernel without MPTCP.
func applyBondConfig(
	raw []byte,
	applier bondApplier,
	register func(upstream_detector.InterfaceEventSink),
	logger bondLogger,
) {
	cfg, err := mptcp_bonding.LoadConfig(raw)
	if err != nil {
		logger.WithError(err).Error("MPTCP bond config invalid; bond disabled")
		return
	}

	if !cfg.Enabled {
		// Disable-path teardown: idempotent; a no-op on kernels without MPTCP.
		if err := applier("/bin/sh", "-c", mptcp_bonding.FlushScript()); err != nil {
			logger.WithError(err).Warn("MPTCP bond disabled; endpoint flush failed")
			return
		}
		if script := cfg.SteeringFlushScript(); script != "" {
			if err := applier("/bin/sh", "-c", script); err != nil {
				logger.WithError(err).Warn("MPTCP bond disabled; steering flush failed")
			}
		}
		logger.Info("MPTCP bond disabled; kernel endpoints flushed")
		return
	}

	// Activation is fail-closed on every reconcile: inspect capabilities and the
	// direct recovery route before touching endpoint state. The event sink still
	// registers when the initial preflight fails, so an uplink that appears after
	// boot can trigger a fresh preflight and recover without a daemon restart.
	run := func(script string) error {
		if err := applier("/bin/sh", "-c", cfg.PreflightScript()); err != nil {
			return fmt.Errorf("MPTCP bond preflight failed; retaining direct failover: %w", err)
		}
		if err := applier("/bin/sh", "-c", script); err != nil {
			return err
		}
		if routingScript := cfg.RoutingApplyScript(); routingScript != "" {
			if err := applier("/bin/sh", "-c", routingScript); err != nil {
				return fmt.Errorf("MPTCP bond policy route/rule reconcile failed: %w", err)
			}
		}
		if proxyScript := cfg.ProxyApplyScript(); proxyScript != "" {
			if err := applier("/bin/sh", "-c", proxyScript); err != nil {
				return fmt.Errorf("MPTCP bond local proxy reconcile failed: %w", err)
			}
		}
		if err := applier("/bin/sh", "-c", cfg.PostReconcileHealthScript()); err != nil {
			if rollback := cfg.RollbackToDirectScript(); rollback != "" {
				if rbErr := applier("/bin/sh", "-c", rollback); rbErr != nil {
					return fmt.Errorf("MPTCP bond health verification failed and rollback failed; manual failover check required: %v: %w", err, rbErr)
				}
			}
			return fmt.Errorf("MPTCP bond health verification failed; rolled back to direct failover: %w", err)
		}
		return nil
	}
	reconciler := mptcp_bonding.NewReconciler(cfg, run)
	register(reconciler)

	if err := reconciler.ReconcileCurrent(); err != nil {
		logger.WithError(err).Error("MPTCP bond initial reconcile failed; direct failover retained")
		return
	}
	// Guest steering is firewall state, not endpoint state, and a reload
	// restarts nodogsplash; it is applied once here rather than on every
	// interface-event reconcile.
	if script := cfg.SteeringApplyScript(); script != "" {
		if err := applier("/bin/sh", "-c", script); err != nil {
			logger.WithError(err).Error("MPTCP bond steering apply failed")
		}
	}
	// #972 observability: the bond wires up late in boot (after merchant
	// construction), and early samples read as false negatives without a
	// positive marker. Log success only after both preflight and reconcile pass.
	logger.Infof("MPTCP bond preflight passed; reconciled %d configured uplink endpoint(s)", len(cfg.EndpointPlan()))
}

// startBondHealthScheduler launches periodic structural health checks when the
// bond is enabled. A failed/timed-out check rolls back owned state to direct
// failover. Disabled configs create no goroutine.
func startBondHealthScheduler(raw []byte, applier bondApplier, logger bondLogger) {
	cfg, err := mptcp_bonding.LoadConfig(raw)
	if err != nil || cfg == nil || !cfg.Enabled {
		return
	}
	run := func(script string) error { return applier("/bin/sh", "-c", script) }
	sched, err := mptcp_bonding.NewHealthScheduler(cfg, 30*time.Second, 30*time.Second, run)
	if err != nil {
		logger.WithError(err).Error("MPTCP bond health scheduler not started")
		return
	}
	go sched.Run(context.Background())
	logger.Info("MPTCP bond health scheduler started")
}

// logrusBondLogger adapts *logrus.Entry to bondLogger. logrus.Entry has every
// method, but WithError returns *logrus.Entry rather than the interface, so the
// adapter exists only to satisfy that one signature.
type logrusBondLogger struct{ e *logrus.Entry }

func (l logrusBondLogger) WithError(err error) bondLogger {
	return logrusBondLogger{l.e.WithError(err)}
}
func (l logrusBondLogger) Info(a ...interface{}) { l.e.Info(a...) }
func (l logrusBondLogger) Infof(f string, a ...interface{}) {
	l.e.Infof(f, a...)
}
func (l logrusBondLogger) Warn(a ...interface{}) { l.e.Warn(a...) }
func (l logrusBondLogger) Warnf(f string, a ...interface{}) {
	l.e.Warnf(f, a...)
}
func (l logrusBondLogger) Error(a ...interface{}) { l.e.Error(a...) }
func (l logrusBondLogger) Errorf(f string, a ...interface{}) {
	l.e.Errorf(f, a...)
}

var _ bondLogger = logrusBondLogger{}
