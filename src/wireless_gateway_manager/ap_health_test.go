package wireless_gateway_manager

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const apHealthStatusFixture = `{
  "radio0": {
    "up": true, "disabled": false, "config": {"disabled": false},
    "interfaces": [
      {"section": "default_radio0", "ifname": "phy0-ap0", "config": {"mode": "ap", "ssid": "!TollGate-TEST", "disabled": false}}
    ]
  },
  "radio1": {
    "up": true, "disabled": false, "config": {"disabled": false},
    "interfaces": [
      {"section": "default_radio1", "ifname": "phy1-ap0", "config": {"mode": "ap", "ssid": "!TollGate-TEST", "disabled": false}},
      {"section": "sta", "ifname": "phy1-sta0", "config": {"mode": "sta", "ssid": "Upstream", "disabled": false}}
    ]
  },
  "radio2": {
    "up": false, "disabled": true, "config": {"disabled": true},
    "interfaces": [
      {"section": "default_radio2", "ifname": "phy2-ap0", "config": {"mode": "ap", "ssid": "!TollGate-TEST", "disabled": true}}
    ]
  }
}`

const healthyHostapdJSON = `{"status":"ENABLED","ssid":"!TollGate-TEST","freq":2412,"channel":1}`

type apHealthHarness struct {
	monitor *APHealthMonitor
	now     time.Time
	// knobs
	operstate   string
	hostapdJSON string
	hostapdErr  error
	reloadErrs  map[string]error
	statusErr   error
	reloads     []string
	hostapdCall int
	statusCalls int
}

func newAPHealthHarness() *apHealthHarness {
	h := &apHealthHarness{
		now:         time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC),
		operstate:   "up",
		hostapdJSON: healthyHostapdJSON,
		reloadErrs:  map[string]error{},
	}
	cfg := APHealthConfig{
		InitialDelay:     time.Nanosecond,
		CheckInterval:    time.Nanosecond,
		FailureThreshold: 2,
		BaseBackoff:      2 * time.Minute,
		MaxBackoff:       10 * time.Minute,
	}
	nowFn := func() time.Time { return h.now }
	m := newAPHealthMonitor(cfg, func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(append([]string{name}, args...), " ")
		switch {
		case name == "ubus" && len(args) >= 3 && args[0] == "call" && args[1] == "network.wireless" && args[2] == "status":
			h.statusCalls++
			if h.statusErr != nil {
				return nil, h.statusErr
			}
			return []byte(apHealthStatusFixture), nil
		case name == "ubus" && len(args) >= 3 && args[0] == "call" && strings.HasPrefix(args[1], "hostapd."):
			h.hostapdCall++
			if h.hostapdErr != nil {
				return nil, h.hostapdErr
			}
			if args[1] == "hostapd.phy1-ap0" {
				return []byte(`{"status":"ENABLED","ssid":"!TollGate-TEST","freq":5180,"channel":36}`), nil
			}
			return []byte(h.hostapdJSON), nil
		case name == "wifi" && len(args) >= 1 && args[0] == "reload":
			key := joined
			h.reloads = append(h.reloads, key)
			return []byte(""), h.reloadErrs[key]
		default:
			return nil, errors.New("unexpected command: " + joined)
		}
	}, func(path string) ([]byte, error) {
		if strings.HasSuffix(path, "/operstate") {
			if strings.Contains(path, "phy1-ap0") {
				return []byte("down\n"), nil
			}
			return []byte(h.operstate + "\n"), nil
		}
		return nil, errors.New("unexpected read: " + path)
	}, nowFn)
	h.monitor = m
	return h
}

func (h *apHealthHarness) advance(d time.Duration) { h.now = h.now.Add(d) }

func TestAPHealthMonitorHealthyAPDoesNotReload(t *testing.T) {
	h := newAPHealthHarness()
	h.advance(time.Second)
	h.monitor.CheckAndRecover()
	if len(h.reloads) != 0 {
		t.Fatalf("healthy AP must not be reloaded, got %v", h.reloads)
	}
	if h.hostapdCall != 1 {
		t.Errorf("hostapd get_status calls = %d, want 1 (AP-only radio0; radio1 has STA and is skipped)", h.hostapdCall)
	}
}

func TestAPHealthMonitorRecoversAfterConsecutiveFailuresWithBackoff(t *testing.T) {
	h := newAPHealthHarness()
	h.operstate = "down"
	h.advance(time.Second)
	h.monitor.CheckAndRecover()
	if len(h.reloads) != 0 {
		t.Fatalf("first unhealthy observation must wait for threshold, got %v", h.reloads)
	}
	h.advance(time.Second)
	h.monitor.CheckAndRecover()
	if len(h.reloads) != 1 || h.reloads[0] != "wifi reload radio0" {
		t.Fatalf("reloads = %v, want [wifi reload radio0]", h.reloads)
	}
	// Within backoff, another unhealthy observation does not reload again.
	h.advance(time.Second)
	h.monitor.CheckAndRecover()
	h.advance(time.Second)
	h.monitor.CheckAndRecover()
	if len(h.reloads) != 1 {
		t.Fatalf("reload during backoff should be suppressed, got %v", h.reloads)
	}
	// Past the 2m backoff and after threshold failures, the next attempt uses
	// the doubled backoff (4m) and reloads once more.
	h.advance(2*time.Minute + time.Second)
	h.monitor.CheckAndRecover()
	h.advance(time.Second)
	h.monitor.CheckAndRecover()
	if len(h.reloads) != 2 {
		t.Fatalf("reloads after backoff = %v, want 2", h.reloads)
	}
	if got := h.monitor.state["radio0"].backoff; got != 8*time.Minute {
		t.Errorf("backoff after second recovery = %v, want 8m", got)
	}
	// Recovery resets when the AP becomes healthy again.
	h.operstate = "up"
	h.advance(10 * time.Minute)
	h.monitor.CheckAndRecover()
	st := h.monitor.state["radio0"]
	if st.failures != 0 || st.backoff != 2*time.Minute || !st.nextRecovery.IsZero() {
		t.Errorf("healthy check did not reset radio state: %+v", st)
	}
	if len(h.reloads) != 2 {
		t.Errorf("healthy check triggered extra reload: %v", h.reloads)
	}
}

func TestAPHealthMonitorDetectsHostapdProblems(t *testing.T) {
	cases := []struct {
		name       string
		json       string
		hostapdErr error
		operstate  string
		wantReload bool
		wantReason string
	}{
		{name: "hostapd disabled", json: `{"status":"DISABLED","ssid":"!TollGate-TEST","freq":2412,"channel":1}`, operstate: "up", wantReload: true, wantReason: "status=DISABLED"},
		{name: "ssid mismatch", json: `{"status":"ENABLED","ssid":"!Other","freq":2412,"channel":1}`, operstate: "up", wantReload: true, wantReason: "expected"},
		{name: "not tuned", json: `{"status":"ENABLED","ssid":"!TollGate-TEST","freq":0,"channel":0}`, operstate: "up", wantReload: true, wantReason: "not tuned"},
		{name: "get_status error", json: healthyHostapdJSON, hostapdErr: errors.New("method not found"), operstate: "up", wantReload: true, wantReason: "get_status failed"},
		{name: "invalid json", json: "not-json", operstate: "up", wantReload: true, wantReason: "invalid JSON"},
		{name: "interface down", json: healthyHostapdJSON, operstate: "down", wantReload: true, wantReason: "operstate=down"},
		{name: "healthy", json: healthyHostapdJSON, operstate: "up", wantReload: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newAPHealthHarness()
			h.hostapdJSON = tc.json
			h.hostapdErr = tc.hostapdErr
			h.operstate = tc.operstate
			// Two observations reach the reload threshold.
			for i := 0; i < 2; i++ {
				h.advance(time.Second)
				h.monitor.CheckAndRecover()
			}
			if tc.wantReload && len(h.reloads) != 1 {
				t.Fatalf("reloads = %v, want 1 for %s", h.reloads, tc.name)
			}
			if !tc.wantReload {
				if len(h.reloads) != 0 {
					t.Fatalf("healthy AP reloaded: %v", h.reloads)
				}
				return
			}
			if len(h.monitor.state) == 0 {
				t.Fatalf("no state recorded")
			}
			// Inspect the checked reasons via checkAP directly for message text.
			reasons := h.monitor.checkAP(apExpectedTarget{Radio: "radio0", Ifname: "phy0-ap0", SSID: "!TollGate-TEST"})
			if len(reasons) == 0 || !strings.Contains(strings.Join(reasons, "; "), tc.wantReason) {
				t.Errorf("reasons = %v, want substring %q", reasons, tc.wantReason)
			}
		})
	}
}

func TestAPHealthMonitorFallsBackToGlobalWifiReload(t *testing.T) {
	h := newAPHealthHarness()
	h.operstate = "down"
	h.reloadErrs["wifi reload radio0"] = errors.New("radio argument unsupported")
	for i := 0; i < 2; i++ {
		h.advance(time.Second)
		h.monitor.CheckAndRecover()
	}
	if len(h.reloads) != 2 || h.reloads[0] != "wifi reload radio0" || h.reloads[1] != "wifi reload" {
		t.Fatalf("reloads = %v, want targeted then fallback", h.reloads)
	}
}

func TestAPHealthMonitorSkipsOnWirelessStatusFailureAndSkipsSTARadio(t *testing.T) {
	h := newAPHealthHarness()
	h.statusErr = errors.New("ubus unavailable")
	h.operstate = "down"
	for i := 0; i < 4; i++ {
		h.advance(time.Second)
		h.monitor.CheckAndRecover()
	}
	if h.hostapdCall != 0 || len(h.reloads) != 0 {
		t.Fatalf("status failure must skip checks/reloads: hostapd=%d reloads=%v", h.hostapdCall, h.reloads)
	}
	h = newAPHealthHarness()
	h.advance(time.Second)
	h.monitor.CheckAndRecover()
	// radio1 carries a STA and must be skipped; radio2 is disabled; only
	// radio0's phy0-ap0 is checked.
	for _, cmd := range h.reloads {
		if strings.Contains(cmd, "radio1") || strings.Contains(cmd, "radio2") {
			t.Errorf("unexpected reload of skipped radio: %q", cmd)
		}
	}
}

func TestExpectedAPTargetsSkipsSTAAndDisabled(t *testing.T) {
	targets, skipped, err := expectedAPTargets([]byte(apHealthStatusFixture))
	if err != nil {
		t.Fatalf("expectedAPTargets: %v", err)
	}
	if len(targets) != 1 || targets[0].Radio != "radio0" || targets[0].Ifname != "phy0-ap0" || targets[0].SSID != "!TollGate-TEST" {
		t.Errorf("targets = %+v, want only radio0 phy0-ap0", targets)
	}
	if !strings.Contains(skipped["radio1"], "STA") {
		t.Errorf("radio1 skip reason = %q, want STA reason", skipped["radio1"])
	}
	if skipped["radio2"] == "" {
		t.Errorf("disabled radio2 should be skipped")
	}
}
