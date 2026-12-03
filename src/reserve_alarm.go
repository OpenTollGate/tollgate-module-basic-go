package main

// The low-budget alarm: the one place reserve.Policy is given a live balance.
//
// reserve.Policy is pure — it decides from a State it is handed. This file
// supplies the State and publishes the result, which is all "optional
// pre-funding and low-budget alarms" needs to become real.
//
// The constraint that matters, and that this file must not break: the alarm is
// an OUTPUT. It never refuses a sale, never gates the bootstrap, and never
// becomes a prerequisite. A router whose wallet is empty sells exactly as well
// as one with headroom, because the customer's first token is forwarded whole.
// If this file ever grows an "if balance is low then refuse" branch, it has
// become the thing the roadmap explicitly forbids.

import (
	"context"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/reserve"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
)

// balanceSource is the only thing this file needs from a wallet: a number, or
// -1 when it cannot be read. Narrow on purpose so the loop can be tested
// without a merchant.
type balanceSource interface {
	GetBalance() uint64
}

// alarmInterval is how often the balance is checked. Alarms are advisory, so a
// coarse interval is right: a busy poll would be a cost with no benefit.
const alarmInterval = 5 * time.Minute

// reservePolicyFrom builds the policy from config.
//
// Zero everywhere means no alarm and no pre-funding, which is the intended
// default: an operator who has configured nothing gets no feature and no noise.
func reservePolicyFrom(alarmBelowSat, targetSat int64, prefunding bool) reserve.Policy {
	return reserve.Policy{
		AlarmBelowSat:     alarmBelowSat,
		TargetSat:         targetSat,
		PrefundingEnabled: prefunding,
	}
}

// runReserveLoop checks the balance until ctx is done, raising an alarm when
// the policy says the balance is low.
//
// The alarm is logged and repeated only when it changes level: a warning every
// five minutes forever is how operators learn to ignore warnings.
func runReserveLoop(ctx context.Context, policy reserve.Policy, src balanceSource, every time.Duration) {
	runReserveLoopWith(ctx, policy, src, every, &alarmState{})
}

// runReserveLoopWith is runReserveLoop with the state supplied, so a test can
// observe what was reported without reaching into a global.
func runReserveLoopWith(ctx context.Context, policy reserve.Policy, src balanceSource, every time.Duration, st *alarmState) {
	if policy.AlarmBelowSat <= 0 || src == nil {
		// Nothing configured, or nothing to read: silence is correct.
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()

	check := func() {
		bal := int64(src.GetBalance())
		alarm, raised := policy.Evaluate(reserve.State{
			BalanceSat: bal,
			ObservedAt: time.Now().UTC(),
		})
		if !raised {
			if st.setIfChanged("") {
				// Say recovery once, so a resolved alarm does not linger as
				// the last thing an operator read.
				mainLogger.Infof("reserve: balance is %d sat, above the %d sat alarm (resolved)",
					bal, policy.AlarmBelowSat)
			}
			return
		}
		if !st.setIfChanged(alarm.Level) {
			return // same level, already reported
		}
		if alarm.Level == "critical" {
			mainLogger.Errorf("reserve: %s", alarm.Message)
			return
		}
		mainLogger.Warnf("reserve: %s", alarm.Message)
	}

	check()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			check()
		}
	}
}

// alarmState remembers what was last reported.
//
// It is a value with a mutex rather than a package global: two merchants in one
// process (a degraded one replaced by a full one) must not share alarm state,
// and a global also means the loop races any test that inspects it.
type alarmState struct {
	mu  sync.Mutex
	lev string
}

// setIfChanged returns true when the level is new, i.e. when this report should
// be emitted.
func (a *alarmState) setIfChanged(level string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lev == level {
		return false
	}
	a.lev = level
	return true
}

// get reports the standing level, for tests.
func (a *alarmState) get() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lev
}

// installReserveAlarm starts the low-budget alarm loop if the operator set a
// threshold.
//
// It is deliberately separate from installSaleGate and does not consult the
// gate mode: the alarm is an output, and an operator who wants a balance
// warning must get one whether or not they also armed the sale gate. Wiring it
// inside the gate branch would have made it a side effect of an unrelated
// setting.
func installReserveAlarm(m merchant.MerchantInterface) {
	cfg := configManager.GetConfig()
	policy := reservePolicyFrom(cfg.ReserveAlarmBelowSat, cfg.ReserveTargetSat, cfg.ReservePrefund)
	if policy.AlarmBelowSat <= 0 {
		return
	}
	src, ok := m.(balanceSource)
	if !ok {
		mainLogger.Errorf("reserve alarm: %T has no readable balance; no alarm will be raised", m)
		return
	}
	mainLogger.Infof("reserve alarm: warning below %d sat (advisory; selling is unaffected)", policy.AlarmBelowSat)
	go runReserveLoop(context.Background(), policy, src, alarmInterval)
}
