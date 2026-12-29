package mptcp_bonding

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHealthSchedulerValidationAndDisabledNoOp(t *testing.T) {
	for _, tc := range []struct{ interval, window time.Duration }{
		{0, 30 * time.Second},
		{MinHealthInterval / 2, 30 * time.Second},
		{MaxHealthInterval + time.Second, 30 * time.Second},
		{30 * time.Second, 0},
		{30 * time.Second, MaxRollbackWindow + time.Second},
	} {
		if _, err := NewHealthScheduler(proxyTestConfig(), tc.interval, tc.window, func(context.Context, string) error { return nil }); err == nil {
			t.Fatalf("invalid scheduler config accepted: %+v", tc)
		}
	}
	called := 0
	s, err := NewHealthScheduler(&Config{}, 30*time.Second, 30*time.Second, func(context.Context, string) error { called++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Check(time.Now()); err != nil || called != 0 {
		t.Fatalf("disabled scheduler must be no-op: err=%v called=%d", err, called)
	}
	c := proxyTestConfig()
	noApplier, _ := NewHealthScheduler(c, 30*time.Second, 30*time.Second, nil)
	if err := noApplier.Check(time.Now()); err == nil {
		t.Fatal("enabled scheduler without applier must refuse")
	}
}

func TestHealthSchedulerSuccessAndFailureRollback(t *testing.T) {
	c := proxyTestConfig()
	var scripts []string
	okSched, _ := NewHealthScheduler(c, 30*time.Second, 30*time.Second, func(_ context.Context, s string) error {
		scripts = append(scripts, s)
		return nil
	})
	if err := okSched.Check(time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(scripts) != 1 || !strings.Contains(scripts[0], "post-reconcile health verification") {
		t.Fatalf("success check scripts wrong: %d", len(scripts))
	}

	scripts = nil
	failSched, _ := NewHealthScheduler(c, 30*time.Second, 30*time.Second, func(_ context.Context, s string) error {
		scripts = append(scripts, s)
		if strings.Contains(s, "post-reconcile health verification") {
			return errors.New("health failed")
		}
		return nil
	})
	err := failSched.Check(time.Now())
	if err == nil || len(scripts) != 2 || !strings.Contains(scripts[1], "owned state rolled back") {
		t.Fatalf("failure must roll back: err=%v scripts=%d", err, len(scripts))
	}
	if strings.Contains(err.Error(), "rollback failed") {
		t.Fatalf("unexpected rollback failure message: %v", err)
	}
}

// TestHealthSchedulerTimeoutTriggersRollback exercises the timeout path. The
// health applier blocks until its context is cancelled, exactly like a
// context-aware exec.CommandContext, so Check's post-timeout join returns
// promptly. scripts is mutex-guarded because the health applier runs on Check's
// worker goroutine while rollback runs on the caller's goroutine; the earlier
// unguarded append was the data race reported in #1397.
func TestHealthSchedulerTimeoutTriggersRollback(t *testing.T) {
	c := proxyTestConfig()
	var mu sync.Mutex
	var scripts []string
	record := func(script string) {
		mu.Lock()
		scripts = append(scripts, script)
		mu.Unlock()
	}
	s, _ := NewHealthScheduler(c, 30*time.Second, MinRollbackWindow, func(ctx context.Context, script string) error {
		record(script)
		if strings.Contains(script, "post-reconcile health verification") {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	err := s.Check(time.Now())
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout not reported: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(scripts) != 2 || !strings.Contains(scripts[1], "owned state rolled back") {
		t.Fatalf("timeout must trigger rollback: %v", scripts)
	}
}

// TestHealthSchedulerTimeoutJoinsWorkerBeforeRollback pins the contract that a
// timed-out health script is not still running when rollback starts: the
// rollback applier observes that the health worker has already returned.
func TestHealthSchedulerTimeoutJoinsWorkerBeforeRollback(t *testing.T) {
	c := proxyTestConfig()
	var workerReturned atomic.Bool
	var rollbackSawWorkerDone bool
	s, _ := NewHealthScheduler(c, 30*time.Second, MinRollbackWindow, func(ctx context.Context, script string) error {
		if strings.Contains(script, "post-reconcile health verification") {
			<-ctx.Done()
			workerReturned.Store(true)
			return ctx.Err()
		}
		rollbackSawWorkerDone = workerReturned.Load()
		return nil
	})
	if err := s.Check(time.Now()); err == nil {
		t.Fatal("expected timeout error")
	}
	if !rollbackSawWorkerDone {
		t.Fatal("rollback ran before the timed-out health worker returned")
	}
}

func TestHealthSchedulerRunStopsOnContextCancel(t *testing.T) {
	s, _ := NewHealthScheduler(proxyTestConfig(), MinHealthInterval, MinRollbackWindow, func(context.Context, string) error { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop on cancelled context")
	}
}
