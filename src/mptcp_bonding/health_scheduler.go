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

// HealthScheduler runs periodic structural health checks for an enabled bond.
// It is fail-closed: a failed or timed-out check runs TollGate's owned-state
// rollback to direct failover. Health script execution is injected so tests
// never touch router state.
type HealthScheduler struct {
	cfg      *Config
	interval time.Duration
	window   time.Duration
	apply    Applier
}

func NewHealthScheduler(cfg *Config, interval, window time.Duration, apply Applier) (*HealthScheduler, error) {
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
func (s *HealthScheduler) Check(now time.Time) error {
	if s == nil || s.cfg == nil || !s.cfg.Enabled {
		return nil
	}
	if s.apply == nil {
		return fmt.Errorf("mptcp_bonding: health scheduler has no applier")
	}
	_ = now
	done := make(chan error, 1)
	go func() {
		done <- s.apply(s.cfg.PostReconcileHealthScript())
	}()
	timer := time.NewTimer(s.window)
	defer timer.Stop()
	var err error
	select {
	case err = <-done:
	case <-timer.C:
		err = fmt.Errorf("health verification timed out after %s", s.window)
	}
	if err == nil {
		return nil
	}
	if rbErr := s.apply(s.cfg.RollbackToDirectScript()); rbErr != nil {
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
