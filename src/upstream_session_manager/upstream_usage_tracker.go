package upstream_session_manager

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/utils"
	"github.com/sirupsen/logrus"
)

// UpstreamUsageTracker polls the upstream gateway for usage information
// and triggers renewal when needed
// NOTE: Payment throttling and state is now handled in UpstreamSession.HandleRenewal()
type UpstreamUsageTracker struct {
	gatewayIP       string
	renewalOffset   uint64
	renewalCallback func(gatewayIP string, currentUsage uint64) error
	// observer is an optional passive sink for every poll result. It must not
	// block or fail the poll path.
	observer func(usage, allotment uint64, pollErr error)

	// State (protected by mu)
	totalAllotment     uint64
	lastUsage          uint64
	lastAllotment      uint64
	pollCount          int       // Track poll count for periodic info logging
	lastPaymentTrigger time.Time // Track when we last triggered a payment
	// lastLoggedClampOffset is the effective (clamped) renewal offset last
	// announced in the log; -1 when the clamp is not binding. It makes the
	// clamp warning transition-triggered instead of per-poll.
	lastLoggedClampOffset int64
	mu                    sync.RWMutex

	// Control
	ticker *time.Ticker
	done   chan struct{}
}

// NewUpstreamUsageTracker creates a new upstream usage tracker
func NewUpstreamUsageTracker(
	gatewayIP string,
	renewalOffset uint64,
	renewalCallback func(string, uint64) error,
) *UpstreamUsageTracker {
	return &UpstreamUsageTracker{
		gatewayIP:             gatewayIP,
		renewalOffset:         renewalOffset,
		renewalCallback:       renewalCallback,
		totalAllotment:        0, // Will be set after first poll
		lastLoggedClampOffset: -1,
		done:                  make(chan struct{}),
	}
}

// Start begins polling the upstream gateway
func (u *UpstreamUsageTracker) Start() error {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.ticker != nil {
		return fmt.Errorf("tracker already started")
	}

	// Poll every 1 second
	u.ticker = time.NewTicker(1 * time.Second)

	go u.monitor()

	logrus.WithFields(logrus.Fields{
		"gateway":        u.gatewayIP,
		"renewal_offset": u.renewalOffset,
	}).Info("⏱️  Upstream usage tracker started")

	return nil
}

// Stop stops the tracker
func (u *UpstreamUsageTracker) Stop() {
	u.mu.Lock()
	defer u.mu.Unlock()

	if u.ticker != nil {
		u.ticker.Stop()
		u.ticker = nil
	}

	select {
	case <-u.done:
		// Already closed
	default:
		close(u.done)
	}

	logrus.WithField("gateway", u.gatewayIP).Info("⏹️  Upstream usage tracker stopped")
}

// monitor polls the upstream gateway and triggers renewal
func (u *UpstreamUsageTracker) monitor() {
	for {
		select {
		case <-u.done:
			return
		case <-u.ticker.C:
			u.poll()
		}
	}
}

// SetObserver installs a passive sink for poll results. Passing nil clears it.
func (u *UpstreamUsageTracker) SetObserver(observer func(usage, allotment uint64, pollErr error)) {
	u.mu.Lock()
	u.observer = observer
	u.mu.Unlock()
}

// observe invokes the passive sink, if any. It reads the observer under the
// lock so SetObserver and a poll cannot race.
func (u *UpstreamUsageTracker) observe(usage, allotment uint64, pollErr error) {
	u.mu.RLock()
	observer := u.observer
	u.mu.RUnlock()
	if observer != nil {
		observer(usage, allotment, pollErr)
	}
}

// poll fetches current usage from upstream
func (u *UpstreamUsageTracker) poll() {
	usage, allotment, err := u.fetchUpstreamUsage()
	u.observe(usage, allotment, err)

	if err != nil {
		logrus.WithFields(logrus.Fields{
			"gateway": u.gatewayIP,
			"error":   err,
		}).Debug("Failed to fetch upstream usage")
		return
	}

	u.mu.Lock()
	u.lastUsage = usage
	u.lastAllotment = allotment
	u.pollCount++
	pollCount := u.pollCount
	previousAllotment := u.totalAllotment

	// Calculate percentage used
	var percentUsed float64
	if allotment > 0 {
		percentUsed = float64(usage) / float64(allotment) * 100
	}

	// Always debug log with human-readable format
	logrus.Debugf("Upstream usage for %s: %s / %s (%.1f%%)",
		u.gatewayIP,
		utils.BytesToHumanReadable(usage),
		utils.BytesToHumanReadable(allotment),
		percentUsed)

	// Info log every 5 seconds (5 polls)
	if pollCount%5 == 0 {
		logrus.Infof("Upstream usage for %s: %s / %s (%.1f%%)",
			u.gatewayIP,
			utils.BytesToHumanReadable(usage),
			utils.BytesToHumanReadable(allotment),
			percentUsed)
	}

	// Detect session state changes
	if allotment == 0 && previousAllotment > 0 {
		// Session expired
		logrus.WithFields(logrus.Fields{
			"gateway":            u.gatewayIP,
			"previous_allotment": previousAllotment,
		}).Info("⚠️  Session expired")
		u.totalAllotment = 0
	} else if allotment > 0 && previousAllotment == 0 {
		// New session created after expiration
		logrus.WithFields(logrus.Fields{
			"gateway":       u.gatewayIP,
			"new_allotment": allotment,
		}).Info("✅ New session created")
		u.totalAllotment = allotment
	} else if allotment > previousAllotment {
		// Allotment increased (renewal completed)
		logrus.WithFields(logrus.Fields{
			"gateway":       u.gatewayIP,
			"new_allotment": allotment,
		}).Info("📈 Allotment increased (renewal completed)")
		u.totalAllotment = allotment
	}
	u.mu.Unlock()

	// Check if we need renewal
	u.checkRenewal(usage, allotment)
}

// fetchUpstreamUsage fetches usage from upstream :2121/usage
func (u *UpstreamUsageTracker) fetchUpstreamUsage() (usage, allotment uint64, err error) {
	url := gatewayURL(u.gatewayIP, "2121", "usage")

	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, 0, err
	}

	return parseUsageResponse(string(body))
}

func parseUsageResponse(body string) (usage, allotment uint64, err error) {
	parts := strings.Split(strings.TrimSpace(body), "/")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid usage response format: %s", body)
	}

	usageInt, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid usage value: %s", parts[0])
	}

	allotmentInt, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid allotment value: %s", parts[1])
	}

	if usageInt == -1 && allotmentInt == -1 {
		return 0, 0, nil
	}

	// Guard against negative values that would underflow on uint64 cast
	if usageInt < 0 || allotmentInt < 0 {
		return 0, 0, fmt.Errorf("negative usage/allotment from upstream: %d/%d", usageInt, allotmentInt)
	}

	return uint64(usageInt), uint64(allotmentInt), nil
}

// checkRenewal checks if renewal is needed and triggers it
// Includes tracker-level throttling to prevent multiple concurrent payment attempts
func (u *UpstreamUsageTracker) checkRenewal(usage, allotment uint64) {
	u.mu.Lock()
	// Throttle at tracker level: don't trigger if we triggered recently (within 10 seconds)
	if time.Since(u.lastPaymentTrigger) < 10*time.Second {
		u.mu.Unlock()
		return
	}
	u.mu.Unlock()

	// If no session exists (0/0), trigger initial payment
	if usage == 0 && allotment == 0 {
		u.mu.Lock()
		u.lastPaymentTrigger = time.Now()
		u.mu.Unlock()

		logrus.WithField("gateway", u.gatewayIP).Info("💳 No session exists, triggering initial payment")

		// Trigger payment in goroutine (non-blocking)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					logrus.WithFields(logrus.Fields{
						"gateway": u.gatewayIP,
						"panic":   r,
					}).Error("🚨 PANIC in payment goroutine!")
				}
			}()

			if err := u.renewalCallback(u.gatewayIP, 0); err != nil {
				logrus.WithFields(logrus.Fields{
					"gateway": u.gatewayIP,
					"error":   err,
				}).Error("❌ Initial payment failed")
			}
		}()
		return
	}

	// Check if we need renewal (usage approaching allotment)
	if allotment > 0 {
		remaining := int64(allotment) - int64(usage)
		// The configured renewal offset may exceed the allotment actually
		// purchasable: the default bytes offset (131,100,000) is larger than
		// the 5 x 22,020,096 = 110,100,480 bytes a typical upstream
		// advertisement quantizes to, which made every bytes-metered session
		// renew at near-zero usage (#430). Never renew while more than half
		// of the current allotment remains.
		effectiveOffset := int64(u.renewalOffset)
		clamped := false
		// Compare in uint64 before any cast (review F3 on #442): a
		// renewal_offset at or above 2^63 is settable through config and
		// would turn negative as int64, silently suppressing renewal.
		// Both casts below stay in range: allotment comes from the wire
		// already gated to MaxInt64 by the usage parser, and an unclamped
		// renewalOffset ≤ allotment/2 is below MaxInt64 as well.
		if half := allotment / 2; u.renewalOffset > half {
			effectiveOffset = int64(half)
			clamped = true
		}

		// Announce the clamp when it (re)binds or its effective value
		// changes — not on every poll, which would spam the log once per
		// second for the whole session lifetime under default config.
		u.mu.Lock()
		shouldLogClamp := clamped && u.lastLoggedClampOffset != effectiveOffset
		if clamped {
			u.lastLoggedClampOffset = effectiveOffset
		} else {
			u.lastLoggedClampOffset = -1
		}
		u.mu.Unlock()

		if shouldLogClamp {
			logrus.WithFields(logrus.Fields{
				"gateway":    u.gatewayIP,
				"configured": u.renewalOffset,
				"effective":  effectiveOffset,
				"allotment":  allotment,
			}).Warn("🔧 Renewal offset exceeds half the allotment — clamped (explicit operator config overridden, #430)")
		}

		if remaining <= effectiveOffset {
			u.mu.Lock()
			u.lastPaymentTrigger = time.Now()
			u.mu.Unlock()

			logrus.WithFields(logrus.Fields{
				"gateway":          u.gatewayIP,
				"usage":            usage,
				"allotment":        allotment,
				"remaining":        remaining,
				"effective_offset": effectiveOffset,
			}).Info("💳 Renewal threshold reached, triggering renewal")

			// Trigger renewal in goroutine (non-blocking)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						logrus.WithFields(logrus.Fields{
							"gateway": u.gatewayIP,
							"panic":   r,
						}).Error("🚨 PANIC in renewal goroutine!")
					}
				}()

				if err := u.renewalCallback(u.gatewayIP, usage); err != nil {
					logrus.WithFields(logrus.Fields{
						"gateway": u.gatewayIP,
						"error":   err,
					}).Error("❌ Renewal failed")
				}
			}()
		}
	}
}

// GetCurrentUsage returns the last known usage
func (u *UpstreamUsageTracker) GetCurrentUsage() uint64 {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return u.lastUsage
}

// GetTotalAllotment returns the total allotment
func (u *UpstreamUsageTracker) GetTotalAllotment() uint64 {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return u.totalAllotment
}
