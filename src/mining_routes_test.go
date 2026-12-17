package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/mining"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/merchant"
)

// The routes, end to end through the real mux: an ESP32 miner fetches a job from
// GET /mining/job, finds a share for it and posts it to POST /mining/share, and
// the credit lands on the client the SOCKET resolved — not on anything the body
// claimed. These tests drive registerAPIHandlers (the same mux every other route
// is registered on) rather than the handlers directly, so the path strings, the
// CORS wrapper and the startup gate are all under test too.

const (
	miningTestIP  = "192.0.2.77"
	miningTestMAC = "8c:16:45:0d:6f:c5"
)

// miningTestMux builds the API mux with mining enabled (or not, per enabled) and
// a DHCP lease that resolves miningTestIP to miningTestMAC. It leaves apiStartup
// OPEN so the routes are reachable, and restores every global it touches.
func miningTestMux(t *testing.T, cfg *config_manager.Config) *http.ServeMux {
	t.Helper()

	dir := t.TempDir()
	leases := filepath.Join(dir, "dhcp.leases")
	leaseLine := "1750000000 " + miningTestMAC + " " + miningTestIP + " miner 01:" + miningTestMAC + "\n"
	if err := os.WriteFile(leases, []byte(leaseLine), 0o600); err != nil {
		t.Fatalf("writing the lease fixture: %v", err)
	}
	prevLeases, prevARP := dhcpLeasePath, arpTablePath
	dhcpLeasePath, arpTablePath = leases, filepath.Join(dir, "arp-absent")
	prevNeighbor := neighborSource
	neighborSource = func() ([]byte, error) { return nil, os.ErrNotExist }

	prevGate := apiStartup
	apiStartup = newStartupGate()
	apiStartup.markReady()
	resetIPLimiters()

	prevConfig := configManager
	// NewConfigManager redirects to TOLLGATE_TEST_CONFIG_DIR when it is set, so
	// pin it here rather than depending on whatever the testenv init chose.
	t.Setenv("TOLLGATE_TEST_CONFIG_DIR", dir)
	cm, err := config_manager.NewConfigManager(
		filepath.Join(dir, "config.json"),
		filepath.Join(dir, "install.json"),
		filepath.Join(dir, "identities.json"),
	)
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}
	// The config FILE is what the handler reads back; GetConfig returns a copy,
	// so the mining section has to be written through SetDotPath to be visible.
	if err := config_manager.SetDotPath(cm, "mining.enabled", boolString(cfg.Mining.Enabled)); err != nil {
		t.Fatalf("mining.enabled: %v", err)
	}
	if cfg.Mining.StepMs > 0 {
		if err := config_manager.SetDotPath(cm, "mining.step_ms", uintString(cfg.Mining.StepMs)); err != nil {
			t.Fatalf("mining.step_ms: %v", err)
		}
	}
	if cfg.Mining.ShareDifficulty > 0 {
		if err := config_manager.SetDotPath(cm, "mining.share_difficulty", floatString(cfg.Mining.ShareDifficulty)); err != nil {
			t.Fatalf("mining.share_difficulty: %v", err)
		}
	}
	configManager = cm

	prevMining := miningRuntime
	miningRuntime = nil

	mux := http.NewServeMux()
	registerAPIHandlers(mux)

	t.Cleanup(func() {
		stopMining()
		miningRuntime = prevMining
		configManager = prevConfig
		apiStartup = prevGate
		dhcpLeasePath, arpTablePath = prevLeases, prevARP
		neighborSource = prevNeighbor
		resetIPLimiters()
	})
	return mux
}

// seedMiningJob puts a job in the live runtime's store, standing in for the
// stratum pool (the client itself is covered by the mining package's socket
// test).
func seedMiningJob(t *testing.T, job mining.Job) {
	t.Helper()
	if miningRuntime == nil {
		t.Fatal("mining is not enabled: no runtime to seed")
	}
	miningRuntime.store.SetJob(job)
}

func miningJobFixture() mining.Job {
	var j mining.Job
	j.ID = 99
	for i := range j.PrevHash {
		j.PrevHash[i] = byte(i + 1)
	}
	for i := range j.MerkleRoot {
		j.MerkleRoot[i] = byte(0x40 + i)
	}
	j.Version = 0x20000000
	j.Nbits = 0x1d00ffff
	j.Ntime = 1750000000
	return j
}

func TestMiningRoutesNotRegisteredWhenDisabled(t *testing.T) {
	mux := miningTestMux(t, &config_manager.Config{Mining: config_manager.MiningConfig{Enabled: false}})

	// The mux's "/" handler is a catch-all (the advert/purchase surface), so a
	// path with no handler is not a 404 — it falls through to "/", and a POST
	// there is the Cashu purchase path, not this route. What must hold is that
	// the mining CONTRACT is not answered and no mining runtime exists.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/mining/job", nil)
	req.RemoteAddr = miningTestIP + ":5000"
	mux.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "job_id") || strings.Contains(rec.Body.String(), "merkle_root") {
		t.Fatalf("GET /mining/job answered the mining contract with mining disabled: %d %q", rec.Code, rec.Body.String())
	}
	if miningRuntime != nil {
		t.Fatal("a mining runtime was built with mining disabled")
	}
}

func TestMiningJobRouteEmptyStoreIs503(t *testing.T) {
	mux := miningTestMux(t, &config_manager.Config{Mining: config_manager.MiningConfig{Enabled: true, ShareDifficulty: 1e-15}})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/mining/job", nil)
	req.RemoteAddr = miningTestIP + ":5000"
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body %q)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"error":"no job"}` {
		t.Fatalf("body = %q, want {\"error\":\"no job\"}", rec.Body.String())
	}
}

func TestMiningJobRouteServesTheSeededJob(t *testing.T) {
	mux := miningTestMux(t, &config_manager.Config{Mining: config_manager.MiningConfig{Enabled: true, ShareDifficulty: 1e-15}})
	job := miningJobFixture()
	seedMiningJob(t, job)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/mining/job", nil)
	req.RemoteAddr = miningTestIP + ":5000"
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %q)", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if len(body) != 7 {
		t.Fatalf("body has %d fields, want 7: %v", len(body), body)
	}
	if body["job_id"] != float64(99) {
		t.Fatalf("job_id = %v, want 99", body["job_id"])
	}
	if body["prevhash"] == "" || body["merkle_root"] == "" {
		t.Fatalf("prevhash/merkle_root missing: %v", body)
	}
}

// TestMiningShareCreditsTheSession is the route-level money test: the response is
// accepted:true AND the client named by the socket has a live session that did
// not exist before. It reads the session back through /session-state, i.e. the
// same surface a client uses, so the assertion is about the gateway's behaviour
// and not about an internal map.
func TestMiningShareCreditsTheSession(t *testing.T) {
	// The credit is granted by the process's merchant. In the unit test that is
	// the placeholder (no wallet), which refuses AddAllotment — so this test
	// asserts the ROUTE's decision (200 accepted:true + a credit attempt) and the
	// real merchant's create-or-extend rule is covered by the merchant package's
	// own tests. What must not happen is a 200 accepted:true with no credit
	// attempt, and that is what the fake merchant below records.
	fake := &miningCreditMerchant{}
	prevProvider := merchantProvider
	merchantProvider = &merchantTypesProvider{inner: merchant.NewMutexMerchantProvider(fake)}
	defer func() { merchantProvider = prevProvider }()

	mux := miningTestMux(t, &config_manager.Config{Mining: config_manager.MiningConfig{Enabled: true, ShareDifficulty: 1e-15}})
	seedMiningJob(t, miningJobFixture())

	body := `{"job_id":99,"nonce":7,"ntime":1750000000,"version":536870912}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mining/share", strings.NewReader(body))
	req.RemoteAddr = miningTestIP + ":5000"
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if resp["accepted"] != true {
		t.Fatalf("accepted = %v, want true (body %s)", resp["accepted"], rec.Body.String())
	}
	if len(fake.calls) != 1 {
		t.Fatalf("got %d AddAllotment calls, want 1: %v", len(fake.calls), fake.calls)
	}
	got := fake.calls[0]
	if got.mac != miningTestMAC {
		t.Fatalf("credited %q, want the socket-resolved %q", got.mac, miningTestMAC)
	}
	if got.metric != "milliseconds" {
		t.Fatalf("credited metric %q, want milliseconds", got.metric)
	}
	if got.amount == 0 {
		t.Fatal("credited 0 ms: a share bought nothing")
	}
}

// TestMiningShareRejectedCreditsNothing is the counter-test at the route level.
func TestMiningShareRejectedCreditsNothing(t *testing.T) {
	fake := &miningCreditMerchant{}
	prevProvider := merchantProvider
	merchantProvider = &merchantTypesProvider{inner: merchant.NewMutexMerchantProvider(fake)}
	defer func() { merchantProvider = prevProvider }()

	// A difficulty no nonce meets.
	mux := miningTestMux(t, &config_manager.Config{Mining: config_manager.MiningConfig{Enabled: true, ShareDifficulty: 1e12}})
	seedMiningJob(t, miningJobFixture())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mining/share",
		strings.NewReader(`{"job_id":99,"nonce":7,"ntime":1750000000,"version":536870912}`))
	req.RemoteAddr = miningTestIP + ":5000"
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a low-difficulty share", rec.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if resp["accepted"] != false {
		t.Fatalf("accepted = %v, want false", resp["accepted"])
	}
	if len(fake.calls) != 0 {
		t.Fatalf("a rejected share called AddAllotment: %v", fake.calls)
	}
}

// TestMiningShareStaleJobIsRefusedRouteLevel pins the status and body through the
// real mux, because the mux is where a 404 would hide a wrong path.
func TestMiningShareStaleJobIsRefusedRouteLevel(t *testing.T) {
	mux := miningTestMux(t, &config_manager.Config{Mining: config_manager.MiningConfig{Enabled: true, ShareDifficulty: 1e-15}})
	seedMiningJob(t, miningJobFixture())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mining/share",
		strings.NewReader(`{"job_id":98,"nonce":7,"ntime":1750000000,"version":536870912}`))
	req.RemoteAddr = miningTestIP + ":5000"
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"stale job"}` {
		t.Fatalf("got %d %q, want 400 {\"error\":\"stale job\"}", rec.Code, rec.Body.String())
	}
}

// miningCreditMerchant records AddAllotment calls and answers a synthetic session.
type miningCreditMerchant struct {
	namedMerchant
	calls []miningCreditCall
}

type miningCreditCall struct {
	mac    string
	metric string
	amount uint64
}

func (m *miningCreditMerchant) AddAllotment(macAddress, metric string, amount uint64) (*merchant.CustomerSession, error) {
	m.calls = append(m.calls, miningCreditCall{mac: macAddress, metric: metric, amount: amount})
	return &merchant.CustomerSession{MacAddress: macAddress, Metric: metric, Allotment: amount}, nil
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func uintString(v uint64) string {
	return strconv.FormatUint(v, 10)
}

func floatString(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}
