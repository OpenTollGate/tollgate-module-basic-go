package wireless_gateway_manager

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

// APHealthConfig tunes the access-point health watchdog. Zero values take the
// defaults from DefaultAPHealthConfig.
type APHealthConfig struct {
	// InitialDelay avoids racing hostapd/netifd while the radio is still
	// coming up at daemon start.
	InitialDelay time.Duration
	// CheckInterval bounds how often the watchdog polls hostapd. The upstream
	// connectivity tick calls CheckAndRecover every FastCheck; this throttle
	// keeps it from hammering ubus.
	CheckInterval time.Duration
	// FailureThreshold requires consecutive unhealthy observations before a
	// radio is reloaded, so a transient ubus timeout during another radio
	// operation does not bounce a healthy AP.
	FailureThreshold int
	// BaseBackoff / MaxBackoff bound automatic recovery attempts per radio.
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
}

// DefaultAPHealthConfig is the production watchdog policy.
func DefaultAPHealthConfig() APHealthConfig {
	return APHealthConfig{
		InitialDelay:     60 * time.Second,
		CheckInterval:    30 * time.Second,
		FailureThreshold: 2,
		BaseBackoff:      2 * time.Minute,
		MaxBackoff:       30 * time.Minute,
	}
}

type wirelessStatusConfig struct {
	Disabled bool `json:"disabled"`
}

type wirelessStatusIface struct {
	Section string `json:"section"`
	Ifname  string `json:"ifname"`
	Config  struct {
		Mode     string `json:"mode"`
		SSID     string `json:"ssid"`
		Disabled bool   `json:"disabled"`
	} `json:"config"`
}

type wirelessStatusRadio struct {
	Up         bool                  `json:"up"`
	Disabled   bool                  `json:"disabled"`
	Config     wirelessStatusConfig  `json:"config"`
	Interfaces []wirelessStatusIface `json:"interfaces"`
}

type hostapdStatus struct {
	Status  string `json:"status"`
	SSID    string `json:"ssid"`
	Channel int    `json:"channel"`
	Freq    int    `json:"freq"`
}

type apRadioState struct {
	failures     int
	backoff      time.Duration
	nextRecovery time.Time
}

// APHealthMonitor watches the router's enabled AP interfaces and automatically
// reloads a radio whose hostapd/AP interface has become unhealthy. It was
// added after a field MT3000 kept phy0-ap0 operstate=up in the kernel yet
// stopped transmitting beacons (new clients could not see the guest SSID)
// until `wifi reload` restored it. The watchdog recovers that class of silent
// AP wedge without restarting tollgate-wrt (which would drop in-flight
// quotes/sessions).
type APHealthMonitor struct {
	cfg APHealthConfig

	mu        sync.Mutex
	startedAt time.Time
	lastCheck time.Time
	state     map[string]*apRadioState

	// Seams for tests; production uses exec/os/time defaults.
	run      func(name string, args ...string) ([]byte, error)
	readFile func(path string) ([]byte, error)
	now      func() time.Time
}

// NewAPHealthMonitor builds a production monitor with exec/ubus/os defaults.
func NewAPHealthMonitor(cfg APHealthConfig) *APHealthMonitor {
	return newAPHealthMonitor(cfg, defaultAPRunCommand, os.ReadFile, time.Now)
}

func newAPHealthMonitor(cfg APHealthConfig, run func(string, ...string) ([]byte, error), readFile func(string) ([]byte, error), now func() time.Time) *APHealthMonitor {
	def := DefaultAPHealthConfig()
	if cfg.InitialDelay == 0 {
		cfg.InitialDelay = def.InitialDelay
	}
	if cfg.CheckInterval == 0 {
		cfg.CheckInterval = def.CheckInterval
	}
	if cfg.FailureThreshold <= 0 {
		cfg.FailureThreshold = def.FailureThreshold
	}
	if cfg.BaseBackoff == 0 {
		cfg.BaseBackoff = def.BaseBackoff
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = def.MaxBackoff
	}
	if cfg.MaxBackoff < cfg.BaseBackoff {
		cfg.MaxBackoff = cfg.BaseBackoff
	}
	if run == nil {
		run = defaultAPRunCommand
	}
	if readFile == nil {
		readFile = os.ReadFile
	}
	if now == nil {
		now = time.Now
	}
	return &APHealthMonitor{
		cfg:       cfg,
		startedAt: now(),
		state:     map[string]*apRadioState{},
		run:       run,
		readFile:  readFile,
		now:       now,
	}
}

func defaultAPRunCommand(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

type apExpectedTarget struct {
	Radio  string
	Ifname string
	SSID   string
}

// expectedAPTargets parses `ubus call network.wireless status` and returns the
// enabled AP interfaces plus which radios to skip (disabled or carrying an
// active STA, where a radio reload would disrupt the upstream uplink).
func expectedAPTargets(data []byte) (targets []apExpectedTarget, skipRadio map[string]string, err error) {
	var radios map[string]wirelessStatusRadio
	if err := json.Unmarshal(data, &radios); err != nil {
		return nil, nil, fmt.Errorf("parse wireless status: %w", err)
	}
	skipRadio = map[string]string{}
	names := make([]string, 0, len(radios))
	for name := range radios {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		radio := radios[name]
		if radio.Disabled || radio.Config.Disabled {
			skipRadio[name] = "radio disabled"
			continue
		}
		hasSTA := false
		for _, iface := range radio.Interfaces {
			if iface.Config.Disabled {
				continue
			}
			if strings.EqualFold(iface.Config.Mode, "sta") {
				hasSTA = true
				break
			}
		}
		if hasSTA {
			// A wifi reload of this radio would bounce the active upstream
			// STA. Leave shared-radio AP+STA operation to the upstream
			// manager rather than fighting it from the AP watchdog.
			skipRadio[name] = "radio carries an active STA uplink"
			continue
		}
		for _, iface := range radio.Interfaces {
			if !strings.EqualFold(iface.Config.Mode, "ap") || iface.Config.Disabled {
				continue
			}
			targets = append(targets, apExpectedTarget{
				Radio:  name,
				Ifname: iface.Ifname,
				SSID:   iface.Config.SSID,
			})
		}
	}
	return targets, skipRadio, nil
}

// CheckAndRecover runs one throttled watchdog pass. It is called from the
// upstream manager's maintenance tick under its writer lease so a recovery
// reload never races a manual upstream operation. It never reloads a radio
// whose APs are healthy, and backs off exponentially per radio on repeated
// failures.
func (m *APHealthMonitor) CheckAndRecover() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	if now.Before(m.startedAt.Add(m.cfg.InitialDelay)) {
		return
	}
	if !m.lastCheck.IsZero() && now.Sub(m.lastCheck) < m.cfg.CheckInterval {
		return
	}
	m.lastCheck = now

	out, err := m.run("ubus", "call", "network.wireless", "status")
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		logger.WithError(err).Debug("AP health check skipped: wireless status unavailable")
		return
	}
	targets, skipped, err := expectedAPTargets(out)
	if err != nil {
		logger.WithError(err).Debug("AP health check skipped: unparseable wireless status")
		return
	}
	for radio, why := range skipped {
		logger.WithFields(logrus.Fields{"radio": radio, "reason": why}).Debug("AP health check skipping radio")
	}

	byRadio := map[string][]apExpectedTarget{}
	for _, t := range targets {
		byRadio[t.Radio] = append(byRadio[t.Radio], t)
	}
	radios := make([]string, 0, len(byRadio))
	for radio := range byRadio {
		radios = append(radios, radio)
	}
	sort.Strings(radios)

	for _, radio := range radios {
		reasons := m.checkRadio(byRadio[radio], out)
		st := m.state[radio]
		if st == nil {
			st = &apRadioState{backoff: m.cfg.BaseBackoff}
			m.state[radio] = st
		}
		if len(reasons) == 0 {
			if st.failures > 0 || !st.nextRecovery.IsZero() {
				logger.WithField("radio", radio).Info("Access point health restored")
			}
			st.failures = 0
			st.backoff = m.cfg.BaseBackoff
			st.nextRecovery = time.Time{}
			continue
		}

		st.failures++
		logger.WithFields(logrus.Fields{
			"radio":    radio,
			"failures": st.failures,
			"reasons":  reasons,
		}).Warn("Access point unhealthy")
		if st.failures < m.cfg.FailureThreshold {
			continue
		}
		if now.Before(st.nextRecovery) {
			logger.WithFields(logrus.Fields{
				"radio":      radio,
				"next_retry": st.nextRecovery.Format(time.RFC3339),
				"reasons":    reasons,
			}).Debug("AP recovery suppressed during per-radio backoff")
			continue
		}

		logger.WithFields(logrus.Fields{
			"radio":   radio,
			"reasons": reasons,
			"backoff": st.backoff.String(),
		}).Info("Attempting automatic AP recovery: reloading radio")
		if err := m.reloadRadio(radio); err != nil {
			logger.WithError(err).WithField("radio", radio).Error("Automatic AP recovery failed")
		} else {
			logger.WithField("radio", radio).Info("Automatic AP recovery issued")
		}
		st.failures = 0
		st.nextRecovery = now.Add(st.backoff)
		st.backoff *= 2
		if st.backoff > m.cfg.MaxBackoff {
			st.backoff = m.cfg.MaxBackoff
		}
	}
}

func (m *APHealthMonitor) checkRadio(targets []apExpectedTarget, statusJSON []byte) []string {
	// A radio can be enabled yet not up in netifd (failed bring-up). Treat
	// that as unhealthy so the reload heuristic can recover it too.
	var radios map[string]wirelessStatusRadio
	if err := json.Unmarshal(statusJSON, &radios); err == nil {
		for _, t := range targets {
			if r, ok := radios[t.Radio]; ok && !r.Up {
				return []string{"radio is not up in netifd"}
			}
		}
	}
	var reasons []string
	for _, t := range targets {
		reasons = append(reasons, m.checkAP(t)...)
	}
	return reasons
}

func (m *APHealthMonitor) checkAP(t apExpectedTarget) []string {
	if t.Ifname == "" {
		return []string{"AP interface has no ifname (not started)"}
	}
	stateBytes, err := m.readFile("/sys/class/net/" + t.Ifname + "/operstate")
	if err != nil {
		return []string{fmt.Sprintf("interface %s missing", t.Ifname)}
	}
	state := strings.TrimSpace(string(stateBytes))
	if state != "up" {
		return []string{fmt.Sprintf("interface %s operstate=%s", t.Ifname, state)}
	}
	out, err := m.run("ubus", "call", "hostapd."+t.Ifname, "get_status")
	if err != nil {
		return []string{fmt.Sprintf("hostapd.%s get_status failed: %v", t.Ifname, err)}
	}
	var st hostapdStatus
	if err := json.Unmarshal(out, &st); err != nil {
		return []string{fmt.Sprintf("hostapd.%s get_status returned invalid JSON: %v", t.Ifname, err)}
	}
	if st.Status != "ENABLED" {
		return []string{fmt.Sprintf("hostapd.%s status=%s", t.Ifname, st.Status)}
	}
	if st.Channel <= 0 || st.Freq <= 0 {
		return []string{fmt.Sprintf("hostapd.%s not tuned (channel=%d freq=%d)", t.Ifname, st.Channel, st.Freq)}
	}
	if t.SSID != "" && st.SSID != t.SSID {
		return []string{fmt.Sprintf("hostapd.%s ssid=%q expected %q", t.Ifname, st.SSID, t.SSID)}
	}
	return nil
}

func (m *APHealthMonitor) reloadRadio(radio string) error {
	// OpenWrt supports targeted reload; fall back to the global form for a
	// host/init that rejects the radio argument.
	if _, err := m.run("wifi", "reload", radio); err == nil {
		return nil
	} else if _, fallbackErr := m.run("wifi", "reload"); fallbackErr != nil {
		return fmt.Errorf("wifi reload %s: %v (fallback wifi reload: %v)", radio, err, fallbackErr)
	}
	return nil
}
