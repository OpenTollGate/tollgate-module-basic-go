package mptcp_bonding

import (
	"context"
	"fmt"
	"time"
)

const (
	MinHealthInterval = time.Second
	MaxHealthInterval = 10 * time.Minute
)

// HealthApplier executes a rendered health or rollback script for the
// scheduler. The context is cancelled when a health check's window elapses, so
// an implementation backed by exec.CommandContext stops a hung script. It must
// return promptly once ctx is cancelled; Check joins the applier before running
// rollback, and a caller that ignores cancellation would stall that join.
//
// It is deliberately separate from Applier (the reconciler's seam) because only
// the scheduler needs a deadline it can propagate into the child process.
type HealthApplier func(ctx context.Context, script string) error

// HealthScheduler runs periodic structural health checks for an enabled bond.
// It is fail-closed: a failed or timed-out check runs TollGate's owned-state
// rollback to direct failover. Health script execution is injected so tests
// never touch router state.
type HealthScheduler struct {
	cfg      *Config
	interval time.Duration
	window   time.Duration
	apply    HealthApplier
}

func NewHealthScheduler(cfg *Config, interval, window time.Duration, apply HealthApplier) (*HealthScheduler, error) {
	if interval < MinHealthInterval || interval > MaxHealthInterval {
		return nil, fmt.Errorf("mptcp_bonding: health interval must be %s..%s", MinHealthInterval, MaxHealthInterval)
	}
	if window < MinRollbackWindow || window > MaxRollbackWindow {
		return nil, fmt.Errorf("mptcp_bonding: health timeout window must be %s..%s", MinRollbackWindow, MaxRollbackWindow)
	}
	return &HealthScheduler{cfg: cfg, interval: interval, window: window, apply: apply}, nil
}

// Check runs one bounded health verification. Failure or timeout triggers the
// owned-state rollback script; the error is returned so the caller logs it.
//
// The health script is run with a context that is cancelled when the window
// elapses, and Check waits for the applier to return before running rollback.
// Without that join a timed-out (still running) health script and the mutating
// rollback script could overlap, which is exactly the #1397 finding; the
// wait is bounded because a cancellable applier stops on ctx cancellation.
func (s *HealthScheduler) Check(now time.Time) error {
	if s == nil || s.cfg == nil || !s.cfg.Enabled {
		return nil
	}
	if s.apply == nil {
		return fmt.Errorf("mptcp_bonding: health scheduler has no applier")
	}
	_ = now
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- s.apply(ctx, s.cfg.PostReconcileHealthScript())
	}()
	timer := time.NewTimer(s.window)
	defer timer.Stop()
	var err error
	select {
	case err = <-done:
	case <-timer.C:
		err = fmt.Errorf("health verification timed out after %s", s.window)
		cancel()
		// Join the health worker so rollback cannot overlap the script that
		// just timed out. Bounded: the applier honours ctx cancellation.
		<-done
	}
	if err == nil {
		return nil
	}
	// Rollback runs on a fresh context: it is the fail-closed action and must
	// not inherit the health check's cancellation.
	if rbErr := s.apply(context.Background(), s.cfg.RollbackToDirectScript()); rbErr != nil {
		return fmt.Errorf("MPTCP bond health failed (%v) and rollback failed: %w", err, rbErr)
	}
	return fmt.Errorf("MPTCP bond health failed; rolled back to direct failover: %w", err)
}

// Run performs checks at the configured interval until ctx is cancelled.
func (s *HealthScheduler) Run(ctx context.Context) {
	if s == nil || s.cfg == nil || !s.cfg.Enabled {
		return
	}
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			_ = s.Check(now)
		}
	}
}
