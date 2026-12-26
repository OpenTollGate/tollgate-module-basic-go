package mining

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

type recordedCredit struct {
	mac    string
	bytes  uint64
	millis uint64
}

type fakeCreditor struct {
	mu      sync.Mutex
	credits []recordedCredit
	fail    error
}

func (f *fakeCreditor) CreditSession(mac string, bytes, millis uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.credits = append(f.credits, recordedCredit{mac: mac, bytes: bytes, millis: millis})
	return nil
}

func (f *fakeCreditor) snapshot() []recordedCredit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedCredit(nil), f.credits...)
}

func testV1Config() config_manager.MiningConfig {
	cfg := config_manager.DefaultMiningConfig()
	cfg.Enabled = true
	cfg.Backend = BackendStratumV1
	cfg.ListenPort = 0 // tests bind an ephemeral listener through Options.Listen
	cfg.UpstreamPool = "127.0.0.1:1"
	cfg.StratumV1.CreditBytesPerDifficulty = 100_000_000
	cfg.StratumV1.CreditMillisPerDifficulty = 10_000_000
	cfg.StratumV1.MinShareDifficulty = 0.000001
	return cfg
}

func TestDisabledBackendIsNoop(t *testing.T) {
	cfg := config_manager.DefaultMiningConfig()
	listenCalled := false
	opts := Options{Listen: func(string, string) (net.Listener, error) {
		listenCalled = true
		return nil, fmt.Errorf("must not listen")
	}}
	b, err := NewBackend(cfg, opts)
	if err != nil {
		t.Fatalf("NewBackend disabled: %v", err)
	}
	if err := b.Start(context.Background()); err != nil {
		t.Fatalf("disabled Start: %v", err)
	}
	if listenCalled {
		t.Fatal("disabled mining backend opened a listener")
	}
	if err := b.Stop(); err != nil {
		t.Fatalf("disabled Stop: %v", err)
	}
	if got := b.Stats(); got != (Stats{}) {
		t.Fatalf("disabled stats = %+v, want zero", got)
	}
}

func TestValidateConfigMatrix(t *testing.T) {
	t.Run("disabled accepts anything", func(t *testing.T) {
		cfg := config_manager.MiningConfig{Enabled: false, Backend: "bogus"}
		if err := ValidateConfig(cfg); err != nil {
			t.Fatalf("disabled config must be accepted: %v", err)
		}
	})
	t.Run("unknown backend", func(t *testing.T) {
		cfg := config_manager.DefaultMiningConfig()
		cfg.Enabled = true
		cfg.Backend = "bogus"
		if err := ValidateConfig(cfg); err == nil {
			t.Fatal("unknown backend accepted")
		}
	})
	t.Run("v1 needs upstream_pool", func(t *testing.T) {
		cfg := config_manager.DefaultMiningConfig()
		cfg.Enabled = true
		cfg.Backend = BackendStratumV1
		cfg.UpstreamPool = ""
		if err := ValidateConfig(cfg); err == nil {
			t.Fatal("stratum_v1 without upstream_pool accepted")
		}
		cfg.UpstreamPool = "pool.example:3333"
		if err := ValidateConfig(cfg); err == nil {
			t.Fatal("stratum_v1 without pool_worker accepted")
		}
		cfg.PoolWorker = "operator.bitaxe"
		if err := ValidateConfig(cfg); err != nil {
			t.Fatalf("valid stratum_v1 rejected: %v", err)
		}
	})
	t.Run("pool mode must be an explicit supported label", func(t *testing.T) {
		cfg := config_manager.DefaultMiningConfig()
		cfg.Enabled = true
		cfg.Backend = BackendStratumV1
		cfg.UpstreamPool = "pool.example:3333"
		cfg.PoolWorker = "operator.bitaxe"
		cfg.PoolMode = "solo"
		if err := ValidateConfig(cfg); err != nil {
			t.Fatalf("valid solo label rejected: %v", err)
		}
		cfg.PoolMode = "unknown"
		if err := ValidateConfig(cfg); err == nil {
			t.Fatal("unknown pool_mode accepted")
		}
	})
	t.Run("v2 needs mint, unit and sockets", func(t *testing.T) {
		cfg := config_manager.DefaultMiningConfig()
		cfg.Enabled = true
		cfg.Backend = BackendStratumV2
		if err := ValidateConfig(cfg); err == nil {
			t.Fatal("stratum_v2 without ehash_mint_url accepted")
		}
		cfg.StratumV2.EhashMintURL = "https://mint.hashpool.dev"
		if err := ValidateConfig(cfg); err == nil {
			t.Fatal("stratum_v2 without settlement limits accepted")
		}
		cfg.StratumV2.MaxSettlementSats = 1
		cfg.StratumV2.MaxDailySettlementSats = 10
		cfg.StratumV2.MaxFeeSats = 1
		cfg.StratumV2.StopOnUnknown = true
		if err := ValidateConfig(cfg); err != nil {
			t.Fatalf("valid stratum_v2 rejected: %v", err)
		}
		cfg.StratumV2.MaxSettlementSats = 11
		if err := ValidateConfig(cfg); err == nil {
			t.Fatal("per-settlement cap above daily cap accepted")
		}
		cfg.StratumV2.MaxSettlementSats = 1
		cfg.StratumV2.StopOnUnknown = false
		if err := ValidateConfig(cfg); err == nil {
			t.Fatal("stratum_v2 without stop_on_unknown accepted")
		}
	})
}

func TestLedgerCreditsAndCaps(t *testing.T) {
	creditor := &fakeCreditor{}
	ledger := NewLedger(config_manager.MiningStratumV1Config{
		CreditBytesPerDifficulty:  100,
		CreditMillisPerDifficulty: 10,
		MinShareDifficulty:        1.0,
		MaxSessionCreditBytes:     250,
		MaxSessionCreditMillis:    40,
	}, creditor)
	mac := "aa:bb:cc:dd:ee:ff"

	bytes, millis, credited, err := ledger.Apply(mac, 2.0)
	if err != nil || !credited || bytes != 200 || millis != 20 {
		t.Fatalf("first apply = (%d,%d,%v,%v), want (200,20,true,nil)", bytes, millis, credited, err)
	}
	bytes, millis, credited, err = ledger.Apply(mac, 2.0)
	if err != nil || !credited || bytes != 50 || millis != 20 {
		t.Fatalf("capped apply = (%d,%d,%v,%v), want (50,20,true,nil)", bytes, millis, credited, err)
	}
	bytes, millis, credited, err = ledger.Apply(mac, 2.0)
	if err != nil || credited || bytes != 0 || millis != 0 {
		t.Fatalf("exhausted cap = (%d,%d,%v,%v), want (0,0,false,nil)", bytes, millis, credited, err)
	}
	if bytes, millis, credited, _ = ledger.Apply(mac, 0.5); credited {
		t.Fatalf("below-min share credited %d/%d", bytes, millis)
	}
	if totalBytes, totalMillis := ledger.TotalFor(mac); totalBytes != 250 || totalMillis != 40 {
		t.Fatalf("totals = %d/%d, want 250/40", totalBytes, totalMillis)
	}
	if got := creditor.snapshot(); len(got) != 2 || got[0].bytes+got[1].bytes != 250 {
		t.Fatalf("creditor calls = %+v", got)
	}
}

func TestLedgerZeroRatesAndSinkFailure(t *testing.T) {
	ledger := NewLedger(config_manager.MiningStratumV1Config{MinShareDifficulty: 1}, &fakeCreditor{})
	if _, _, credited, _ := ledger.Apply("aa:bb:cc:dd:ee:ff", 100); credited {
		t.Fatal("zero rates must not credit")
	}
	creditor := &fakeCreditor{fail: fmt.Errorf("nds down")}
	ledger = NewLedger(config_manager.MiningStratumV1Config{CreditBytesPerDifficulty: 10, MinShareDifficulty: 1}, creditor)
	if _, _, credited, err := ledger.Apply("aa:bb:cc:dd:ee:ff", 1); credited || err == nil {
		t.Fatalf("sink failure = credited %v err %v, want false/error", credited, err)
	}
	if b, m := ledger.TotalFor("aa:bb:cc:dd:ee:ff"); b != 0 || m != 0 {
		t.Fatalf("failed credit updated state: %d/%d", b, m)
	}
}

func TestValidateSV1ShareRejectsBadInputs(t *testing.T) {
	job := &sv1Job{ID: "j", PrevHash: strings.Repeat("00", 32), Coinb1: "01000000", Coinb2: "00000000", Version: "20000000", Nbits: "1d00ffff", Ntime: "5f5e1000"}
	if err := validateSV1Share(nil, "abcd", 4, "00000000", "5f5e1000", "00000000", 1); err == nil {
		t.Fatal("nil job accepted")
	}
	if err := validateSV1Share(job, "", 4, "00000000", "5f5e1000", "00000000", 1); err == nil {
		t.Fatal("missing extranonce1 accepted")
	}
	if err := validateSV1Share(job, "abcd", 4, "0000", "5f5e1000", "00000000", 1); err == nil {
		t.Fatal("short extranonce2 accepted")
	}
	if err := validateSV1Share(job, "abcd", 4, "00000000", "5f5e1000", "zzzzzzzz", 1); err == nil {
		t.Fatal("non-hex nonce accepted")
	}
	if err := validateSV1Share(job, "abcd", 4, "00000000", "5f5e1000", "00000000", 0); err == nil {
		t.Fatal("zero difficulty accepted")
	}
	// difficulty 1e9 makes the target astronomically small: nonce 0 must fail.
	if err := validateSV1Share(job, "abcd", 4, "00000000", "5f5e1000", "00000000", 1e9); err == nil {
		t.Fatal("impossible share accepted")
	}
}

func TestStratumV1ProxyCreditsPoolAcceptedShares(t *testing.T) {
	poolLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen pool: %v", err)
	}
	defer poolLn.Close()

	cfg := testV1Config()
	cfg.UpstreamPool = poolLn.Addr().String()
	creditor := &fakeCreditor{}
	var poolConnCount atomic.Int32
	poolDone := make(chan struct{})
	go func() {
		defer close(poolDone)
		for {
			conn, err := poolLn.Accept()
			if err != nil {
				return
			}
			poolConnCount.Add(1)
			go serveMockPool(conn)
		}
	}()

	b := newStratumV1Backend(cfg, Options{
		Creditor: creditor,
		Resolver: func(string) (string, error) { return "AA:BB:CC:DD:EE:FF", nil },
		Listen:   func(string, string) (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") },
	})
	if err := b.Start(context.Background()); err != nil {
		t.Fatalf("start backend: %v", err)
	}
	defer func() {
		_ = b.Stop()
		_ = poolLn.Close()
		<-poolDone
	}()

	client, err := net.Dial("tcp", b.Addr())
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer client.Close()
	reader := bufio.NewReader(client)
	writeLine := func(v interface{}) {
		raw, _ := json.Marshal(v)
		if _, err := client.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write client: %v", err)
		}
	}
	readMsg := func() stratumMessage {
		_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read proxy line: %v", err)
		}
		var msg stratumMessage
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &msg); err != nil {
			t.Fatalf("decode proxy line %q: %v", line, err)
		}
		return msg
	}

	writeLine(map[string]interface{}{"id": 1, "method": "mining.subscribe", "params": []interface{}{"test/1.0"}})
	// subscribe response + difficulty + notify are pushed by the mock pool.
	for {
		msg := readMsg()
		if msg.Method == "mining.notify" {
			break
		}
	}
	// Give the client-side reader a moment to ingest notify/difficulty before
	// submitting; the proxy processes server lines in order, and notify is last.
	job := &sv1Job{ID: "job1", PrevHash: strings.Repeat("00", 32), Coinb1: "01000000", Coinb2: "00000000", Version: "20000000", Nbits: "1d00ffff", Ntime: "5f5e1000"}
	nonce := mineTestNonce(t, job, "abcdef01", 4, "00000000", "5f5e1000", 0.000001)

	writeLine(map[string]interface{}{"id": 2, "method": "mining.submit", "params": []string{"worker", "job1", "00000000", "5f5e1000", nonce}})
	for {
		msg := readMsg()
		if idKey(msg.ID) == "2" {
			break
		}
	}
	waitFor(t, func() bool { return b.Stats().Credited >= 1 })
	stats := b.Stats()
	if stats.Accepted < 1 || stats.Credited != 1 {
		t.Fatalf("stats after valid share = %+v, want accepted>=1 credited=1", stats)
	}
	if stats.CreditedBytes != 100 || stats.CreditedMillis != 10 {
		t.Fatalf("credited = %d bytes/%d millis, want 100/10", stats.CreditedBytes, stats.CreditedMillis)
	}
	credits := creditor.snapshot()
	if len(credits) != 1 || credits[0].mac != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("creditor calls = %+v", credits)
	}

	// Replayed identical submit: pool accepts again, but no second credit.
	writeLine(map[string]interface{}{"id": 3, "method": "mining.submit", "params": []string{"worker", "job1", "00000000", "5f5e1000", nonce}})
	for {
		msg := readMsg()
		if idKey(msg.ID) == "3" {
			break
		}
	}
	waitFor(t, func() bool { return b.Stats().Duplicate >= 1 })
	if got := b.Stats().Credited; got != 1 {
		t.Fatalf("duplicate submit credited again: %d", got)
	}

	// Unknown job: pool accepts, local validation rejects credit.
	writeLine(map[string]interface{}{"id": 4, "method": "mining.submit", "params": []string{"worker", "missing-job", "00000000", "5f5e1000", nonce}})
	for {
		msg := readMsg()
		if idKey(msg.ID) == "4" {
			break
		}
	}
	waitFor(t, func() bool { return b.Stats().Invalid >= 1 })
	if got := b.Stats().Credited; got != 1 {
		t.Fatalf("unknown-job submit credited: %d", got)
	}
}

func serveMockPool(conn net.Conn) {
	defer conn.Close()
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg stratumMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		id := strings.TrimSpace(string(msg.ID))
		if id == "" {
			id = "null"
		}
		switch msg.Method {
		case "mining.subscribe":
			_, _ = io.WriteString(conn, `{"id":`+id+`,"result":[[["mining.set_difficulty","x"]],"abcdef01",4],"error":null}`+"\n")
			_, _ = io.WriteString(conn, `{"id":null,"method":"mining.set_difficulty","params":[0.000001]}`+"\n")
			_, _ = io.WriteString(conn, `{"id":null,"method":"mining.notify","params":["job1","`+strings.Repeat("00", 32)+`","01000000","00000000",[],"20000000","1d00ffff","5f5e1000",true]}`+"\n")
		case "mining.submit":
			_, _ = io.WriteString(conn, `{"id":`+id+`,"result":true,"error":null}`+"\n")
		default:
			_, _ = io.WriteString(conn, `{"id":`+id+`,"result":true,"error":null}`+"\n")
		}
	}
}

func mineTestNonce(t *testing.T, job *sv1Job, ex1 string, ex2Size int, ex2, ntime string, difficulty float64) string {
	t.Helper()
	for i := 0; i < 2_000_000; i++ {
		nonce := fmt.Sprintf("%08x", i)
		if validateSV1Share(job, ex1, ex2Size, ex2, ntime, nonce, difficulty) == nil {
			return nonce
		}
	}
	t.Fatal("could not find a test nonce")
	return ""
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func TestStratumV2SidecarBridge(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "sv2.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	cfg := config_manager.DefaultMiningConfig()
	cfg.Enabled = true
	cfg.Backend = BackendStratumV2
	cfg.ListenPort = 3333
	cfg.StratumV1.CreditBytesPerDifficulty = 100
	cfg.StratumV1.CreditMillisPerDifficulty = 10
	cfg.StratumV1.MinShareDifficulty = 1.0
	cfg.StratumV1.MaxSessionCreditBytes = 300
	cfg.StratumV2.EhashMintURL = "https://mint.hashpool.dev"
	cfg.StratumV2.Unit = "ehash-epoch"
	cfg.StratumV2.SidecarSocket = sock
	cfg.StratumV2.CDKSocket = filepath.Join(dir, "cdk.sock")
	cfg.StratumV2.MintKeysetID = "keyset-1"
	cfg.StratumV2.MaxSettlementSats = 1
	cfg.StratumV2.MaxDailySettlementSats = 10
	cfg.StratumV2.MaxFeeSats = 1
	cfg.StratumV2.StopOnUnknown = true

	creditor := &fakeCreditor{}
	var tokenMu sync.Mutex
	var tokens []string
	opts := Options{
		Creditor: creditor,
		Resolver: func(ip string) (string, error) { return "aa:bb:cc:dd:ee:11", nil },
		TokenSink: func(mac, token, unit string) error {
			tokenMu.Lock()
			defer tokenMu.Unlock()
			tokens = append(tokens, mac+":"+token+":"+unit)
			return nil
		},
	}
	b, err := NewBackend(cfg, opts)
	if err != nil {
		t.Fatalf("NewBackend v2: %v", err)
	}

	handshakeCh := make(chan string, 1)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		handshakeCh <- line
		events := []string{
			`{"type":"share","client_mac":"AA:BB:CC:DD:EE:11","difficulty":2,"accepted":true,"ehash_token":"cashuBtoken","unit":"ehash-epoch"}`,
			`{"type":"share","client_ip":"10.0.0.5","difficulty":2,"accepted":true}`,
			`{"type":"share","client_mac":"AA:BB:CC:DD:EE:11","difficulty":2,"accepted":false}`,
			`not-json`,
		}
		for _, ev := range events {
			_, _ = io.WriteString(conn, ev+"\n")
		}
		// Keep the connection open until the backend stops.
		_, _ = io.Copy(io.Discard, reader)
	}()

	if err := b.Start(context.Background()); err != nil {
		t.Fatalf("start v2 backend: %v", err)
	}
	select {
	case line := <-handshakeCh:
		var hs map[string]interface{}
		if err := json.Unmarshal([]byte(line), &hs); err != nil {
			t.Fatalf("handshake not JSON: %v (%q)", err, line)
		}
		if hs["type"] != "config" || hs["protocol_version"].(float64) != SidecarProtocolVersion {
			t.Fatalf("bad handshake: %v", hs)
		}
		if hs["ehash_mint_url"] != cfg.StratumV2.EhashMintURL || hs["unit"] != "ehash-epoch" || hs["cdk_socket"] != cfg.StratumV2.CDKSocket {
			t.Fatalf("handshake missing config fields: %v", hs)
		}
		if _, ok := hs["pool_password"]; ok {
			t.Fatal("handshake leaked pool_password field")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sidecar handshake not received")
	}

	waitFor(t, func() bool { return b.Stats().Credited >= 2 && b.Stats().EhashTokens >= 1 })
	stats := b.Stats()
	if stats.Accepted != 2 || stats.Rejected != 1 || stats.Submits != 3 {
		t.Fatalf("v2 stats = %+v", stats)
	}
	if stats.CreditedBytes != 300 || stats.CreditedMillis != 40 {
		// first share 200/20, second 100/20 (cap 300)
		t.Fatalf("v2 credit = %d/%d, want 300/40", stats.CreditedBytes, stats.CreditedMillis)
	}
	tokenMu.Lock()
	gotTokens := append([]string(nil), tokens...)
	tokenMu.Unlock()
	if len(gotTokens) != 1 || gotTokens[0] != "aa:bb:cc:dd:ee:11:cashuBtoken:ehash-epoch" {
		t.Fatalf("token sink calls = %v", gotTokens)
	}
	if err := b.Stop(); err != nil {
		t.Fatalf("stop v2: %v", err)
	}
	select {
	case <-serverDone:
	case <-time.After(5 * time.Second):
		t.Fatal("sidecar accept goroutine did not exit")
	}
}

func TestSidecarHandshakeCarriesNoSecret(t *testing.T) {
	cfg := config_manager.DefaultMiningConfig()
	cfg.Enabled = true
	cfg.Backend = BackendStratumV2
	cfg.PoolPassword = "super-secret-pool-password"
	cfg.StratumV2.EhashMintURL = "https://mint.example"
	cfg.StratumV2.MaxSettlementSats = 1
	cfg.StratumV2.MaxDailySettlementSats = 10
	cfg.StratumV2.MaxFeeSats = 1
	cfg.StratumV2.StopOnUnknown = true
	raw, err := SidecarHandshakeForTest(cfg)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if strings.Contains(string(raw), "super-secret") || strings.Contains(string(raw), "pool_password") {
		t.Fatalf("handshake leaked secret: %s", raw)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode handshake: %v", err)
	}
	for key, want := range map[string]any{
		"max_settlement_sats":       float64(1),
		"max_daily_settlement_sats": float64(10),
		"max_fee_sats":              float64(1),
		"stop_on_unknown":           true,
	} {
		if got[key] != want {
			t.Errorf("handshake %s = %#v, want %#v", key, got[key], want)
		}
	}
}

func TestCanonicalMAC(t *testing.T) {
	for in, want := range map[string]string{
		"AA:BB:CC:DD:EE:FF": "aa:bb:cc:dd:ee:ff",
		"aa-bb-cc-dd-ee-ff": "aa:bb:cc:dd:ee:ff",
	} {
		got, err := CanonicalMAC(in)
		if err != nil || got != want {
			t.Errorf("CanonicalMAC(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := CanonicalMAC("not-a-mac"); err == nil {
		t.Fatal("invalid MAC accepted")
	}
}

func TestDefaultMACResolverOnMissingIP(t *testing.T) {
	if _, err := DefaultMACResolver(""); err == nil {
		t.Fatal("empty IP accepted")
	}
}

// Keep os imported for future test fixtures that create sockets; explicitly
// referenced here to avoid an unused import when tests are trimmed.
var _ = os.TempDir
