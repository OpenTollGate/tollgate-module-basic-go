package mining

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

// The stratum client's whole job is to put a CORRECT job in the Store. A wrong
// prevhash swizzle or merkle fold produces a header whose hashes never meet the
// network target — the miner would hash forever and the gateway would credit
// nothing — so these tests pin the byte order against hand-computed values
// rather than against the code's own output.

func TestHeaderPrevHashReversesEachWord(t *testing.T) {
	// prevhash as a pool sends it: word 0 is 0000000000000000000000000000000
	// ... use a readable pattern instead: eight words 01020304, 05060708, ...
	in := "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	got, err := headerPrevHash(in)
	if err != nil {
		t.Fatalf("headerPrevHash: %v", err)
	}
	want := "04030201080706050c0b0a09100f0e0d14131211181716151c1b1a19201f1e1d"
	if hex.EncodeToString(got[:]) != want {
		t.Fatalf("prevhash = %s, want %s", hex.EncodeToString(got[:]), want)
	}

	if _, err := headerPrevHash("00"); err == nil {
		t.Fatal("a 1-byte prevhash must be refused")
	}
	if _, err := headerPrevHash("zz"); err == nil {
		t.Fatal("a non-hex prevhash must be refused")
	}
}

func TestHexUint32RoundTripsThroughTheHeader(t *testing.T) {
	// version/nbits/ntime arrive as hex in header order; Job.Header writes them
	// back big-endian, so the round trip must be byte-exact.
	for _, tc := range []struct{ hexStr string }{
		{"20000000"}, {"1d00ffff"}, {"66f2a1b0"}, {"00000000"}, {"ffffffff"},
	} {
		v, err := hexUint32(tc.hexStr)
		if err != nil {
			t.Fatalf("hexUint32(%s): %v", tc.hexStr, err)
		}
		var h [80]byte
		putBE32(h[0:4], v)
		if got := hex.EncodeToString(h[0:4]); got != tc.hexStr {
			t.Fatalf("round trip of %s = %s", tc.hexStr, got)
		}
	}
	if _, err := hexUint32("2000"); err == nil {
		t.Fatal("a 2-byte field must be refused")
	}
}

func TestJobIDToUint32IsDeterministicAndNumericFriendly(t *testing.T) {
	if got := jobIDToUint32("1234"); got != 1234 {
		t.Fatalf("numeric job id 1234 became %d", got)
	}
	// A pool that names jobs "a1b2c3" must still get ONE stable number per job,
	// or every share against it would be stale.
	a := jobIDToUint32("a1b2c3")
	b := jobIDToUint32("a1b2c3")
	if a != b {
		t.Fatalf("non-numeric job id is not stable: %d vs %d", a, b)
	}
	if a == jobIDToUint32("a1b2c4") {
		t.Fatalf("two different job ids collapsed to %d", a)
	}
}

// TestMerkleRootFromNotify checks the fold against a hand computation: with no
// branches the header root is the double-SHA256 of the coinbase, byte-reversed.
func TestMerkleRootFromNotify(t *testing.T) {
	c := &StratumClient{cfg: StratumConfig{}.withDefaults(), store: NewStore()}
	c.extranonce1 = "deadbeef"
	c.extranonce2Size = 4

	coinb1 := "01000000"
	coinb2 := "ffffffff"
	coinbaseHex := coinb1 + "deadbeef" + "00000000" + coinb2
	coinbase, err := hex.DecodeString(coinbaseHex)
	if err != nil {
		t.Fatalf("fixture coinbase: %v", err)
	}
	first := sha256.Sum256(coinbase)
	inner := sha256.Sum256(first[:])

	got, err := c.merkleRootForHeader("1", coinb1, coinb2, nil)
	if err != nil {
		t.Fatalf("merkleRootForHeader: %v", err)
	}
	for i := 0; i < 32; i++ {
		if got[i] != inner[31-i] {
			t.Fatalf("root[%d] = %02x, want the byte-reversed double-SHA256 %02x", i, got[i], inner[31-i])
		}
	}

	// One branch: root = dsha(root || branch), then reversed.
	branch := strings.Repeat("11", 32)
	rawBranch, _ := hex.DecodeString(branch)
	pair := append(inner[:], rawBranch...)
	p1 := sha256.Sum256(pair)
	withBranch := sha256.Sum256(p1[:])

	got2, err := c.merkleRootForHeader("1", coinb1, coinb2, []string{branch})
	if err != nil {
		t.Fatalf("merkleRootForHeader with a branch: %v", err)
	}
	for i := 0; i < 32; i++ {
		if got2[i] != withBranch[31-i] {
			t.Fatalf("root with branch [%d] = %02x, want %02x", i, got2[i], withBranch[31-i])
		}
	}
}

func TestMerkleRootRefusesUnusableInput(t *testing.T) {
	c := &StratumClient{cfg: StratumConfig{}.withDefaults(), store: NewStore()}
	// No subscription yet: no extranonce, so no coinbase can be built.
	if _, err := c.merkleRootForHeader("1", "00", "00", nil); err == nil {
		t.Fatal("a job with no extranonce must be refused rather than guessed")
	}
	c.extranonce1 = "ab"
	c.extranonce2Size = 1
	if _, err := c.merkleRootForHeader("1", "zz", "00", nil); err == nil {
		t.Fatal("a non-hex coinbase must be refused")
	}
	if _, err := c.merkleRootForHeader("1", "00", "00", []string{"nothex"}); err == nil {
		t.Fatal("a bad merkle branch must be refused")
	}
}

// TestStratumClientPublishesAJobFromAPool drives the real client against a real
// socket: it subscribes, authorizes, receives a mining.notify and must leave the
// Store holding a job whose header fields are exactly the ones the pool sent.
func TestStratumClientPublishesAJobFromAPool(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	const (
		prevhash = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
		version  = "20000000"
		nbits    = "1d00ffff"
		ntime    = "66f2a1b0"
	)
	poolDone := make(chan struct{})
	go func() {
		defer close(poolDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		rd := bufio.NewReader(conn)
		// subscribe -> reply with extranonce1/extranonce2_size
		if _, err := rd.ReadString('\n'); err != nil {
			return
		}
		conn.Write([]byte(`{"id":0,"result":[[["mining.notify","abc"]],"deadbeef",4],"error":null}` + "\n"))
		// authorize -> true
		if _, err := rd.ReadString('\n'); err != nil {
			return
		}
		conn.Write([]byte(`{"id":1,"result":true,"error":null}` + "\n"))
		notify := map[string]any{
			"id":     nil,
			"method": "mining.notify",
			"params": []any{"42", prevhash, "01000000", "ffffffff", []string{},
				version, nbits, ntime, true},
		}
		line, _ := json.Marshal(notify)
		conn.Write(append(line, '\n'))
		time.Sleep(300 * time.Millisecond)
	}()

	store := NewStore()
	client := NewStratumClient(StratumConfig{
		Address:        ln.Addr().String(),
		Worker:         "test.worker",
		ReconnectDelay: time.Hour, // never reconnect within this test
	}, store)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = client.Start(ctx) }()

	var job Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := store.CurrentJob(); ok {
			job = j
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if job.ID == 0 && job.Ntime == 0 {
		t.Fatal("the client published no job")
	}

	if job.ID != 42 {
		t.Fatalf("job id = %d, want 42", job.ID)
	}
	wantPrev, _ := headerPrevHash(prevhash)
	if job.PrevHash != wantPrev {
		t.Fatalf("prevhash = %x, want the word-reversed pool value %x", job.PrevHash, wantPrev)
	}
	if got := hex.EncodeToString([]byte{byte(job.Version >> 24), byte(job.Version >> 16), byte(job.Version >> 8), byte(job.Version)}); got != version {
		t.Fatalf("version = %s, want %s", got, version)
	}
	if got := hex.EncodeToString([]byte{byte(job.Nbits >> 24), byte(job.Nbits >> 16), byte(job.Nbits >> 8), byte(job.Nbits)}); got != nbits {
		t.Fatalf("nbits = %s, want %s", got, nbits)
	}
	if got := hex.EncodeToString([]byte{byte(job.Ntime >> 24), byte(job.Ntime >> 16), byte(job.Ntime >> 8), byte(job.Ntime)}); got != ntime {
		t.Fatalf("ntime = %s, want %s", got, ntime)
	}

	cancel()
	_ = client.Close()
	<-poolDone
}

// TestStratumClientSurvivesGarbageFromThePool pins that a hostile or broken pool
// cannot take the gateway down or leave a half-built job in the Store.
func TestStratumClientSurvivesGarbageFromThePool(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())
	client := NewStratumClient(StratumConfig{}.withDefaults(), store)

	for _, line := range []string{
		`not json`,
		`{}`,
		`{"method":"mining.notify","params":[]}`,
		`{"method":"mining.notify","params":["1","zz","a","b",[],"20000000","1d00ffff","66f2a1b0",true]}`,
		`{"method":"mining.notify","params":["1","` + strings.Repeat("00", 32) + `","a","b",[],"20000000","1d00ffff","66f2a1b0",true]}`,
	} {
		client.handleLine([]byte(line))
	}

	// The previous job is still on offer: garbage is ignored, not applied.
	if j, ok := store.CurrentJob(); !ok || j.ID != easyJob().ID {
		t.Fatalf("garbage replaced the current job: %+v ok=%v", j, ok)
	}
}
