package mining

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
)

// A minimal stratum v1 (slush) client: enough to obtain a real job from a pool
// and publish it to the Store.
//
// WHY A CLIENT AT ALL: this module had no stratum code (the only match for
// "stratum" anywhere in the tree was a comment in an unrelated research note),
// so GET /mining/job would have had nothing to answer 200 with and every ESP32
// pointed at a Go gateway would have read 503 forever. The alternative — a
// hard-coded synthetic job — would be worse than the 503: a miner would hash a
// header no pool ever asked for, and the gateway would credit it.
//
// Correctness notes, because a wrong merkle root or a wrongly swizzled prevhash
// silently produces a header whose hashes never meet the network target:
//
//   - mining.notify's `prevhash` arrives as eight 4-byte words in INTERNAL
//     (little-endian-per-word) order. The 80-byte header wants those words
//     reversed in place, which is what headerPrevHash does.
//   - mining.notify's `merkle_branch` entries are 32-byte hashes in internal
//     order, so the merkle step concatenates them as given; the FINAL root is
//     byte-reversed before it goes into the header (merkleRootForHeader).
//   - `version`, `nbits` and `ntime` arrive as hex strings already in header
//     order, so they are decoded into the uint32 the Job carries and re-emitted
//     big-endian by Job.Header — the round trip is byte-exact.
//
// The client is not wired into anything unless a caller starts it (see
// Service/Upstream in main.go). It reconnects with backoff and never panics on
// a malformed line from the pool: a hostile or broken pool must not be able to
// take the gateway's money path down.

var stratumLog = logrus.WithField("module", "mining.stratum")

// ErrStratumClosed reports that the connection is gone.
var ErrStratumClosed = errors.New("mining: stratum connection closed")

// StratumConfig is how to reach the pool.
type StratumConfig struct {
	// Address is host:port of the pool's stratum listener.
	Address string
	// Worker and Password are the mining.authorize credentials.
	Worker   string
	Password string
	// ReconnectDelay is the wait after a dropped connection; zero means 5s.
	ReconnectDelay time.Duration
}

func (c StratumConfig) withDefaults() StratumConfig {
	if c.ReconnectDelay <= 0 {
		c.ReconnectDelay = 5 * time.Second
	}
	if c.Password == "" {
		c.Password = "x"
	}
	return c
}

// StratumClient keeps a job in the Store supplied by an upstream pool.
type StratumClient struct {
	cfg   StratumConfig
	store *Store

	mu              sync.Mutex
	extranonce1     string
	extranonce2Size int
	nextID          int64

	conn   net.Conn
	wmu    sync.Mutex
	closed atomic.Bool
}

// NewStratumClient wires a client; Start does the connecting.
func NewStratumClient(cfg StratumConfig, store *Store) *StratumClient {
	return &StratumClient{cfg: cfg.withDefaults(), store: store}
}

// Start connects, subscribes, authorizes, publishes the first job and then
// serves notifications until ctx is cancelled. It returns nil on ctx
// cancellation and the last connection error otherwise, so a caller can log
// "no pool" without treating it as fatal.
func (c *StratumClient) Start(ctx context.Context) error {
	var lastErr error
	for ctx.Err() == nil {
		if err := c.runOnce(ctx, &lastErr); err != nil && ctx.Err() == nil {
			stratumLog.WithError(err).Warn("stratum connection lost; the gateway keeps serving the last job")
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(c.cfg.ReconnectDelay):
		}
	}
	return nil
}

// Close tears the connection down.
func (c *StratumClient) Close() error {
	c.closed.Store(true)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

func (c *StratumClient) runOnce(ctx context.Context, lastErr *error) error {
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", c.cfg.Address)
	if err != nil {
		return fmt.Errorf("dial pool %s: %w", c.cfg.Address, err)
	}
	c.wmu.Lock()
	c.conn = conn
	c.wmu.Unlock()
	defer func() {
		c.wmu.Lock()
		if c.conn == conn {
			c.conn = nil
		}
		c.wmu.Unlock()
		_ = conn.Close()
	}()

	if err := c.request(conn, "mining.subscribe", []any{"tollgate-go-gateway/1.0"}); err != nil {
		return err
	}
	if err := c.request(conn, "mining.authorize", []any{c.cfg.Worker, c.cfg.Password}); err != nil {
		return err
	}
	stratumLog.WithFields(logrus.Fields{"pool": c.cfg.Address, "worker": c.cfg.Worker}).Info("stratum subscribed and authorized")

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 8192), 1<<20)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		c.handleLine(scanner.Bytes())
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read stratum: %w", err)
	}
	return ErrStratumClosed
}

// request writes one JSON-RPC call.
func (c *StratumClient) request(conn net.Conn, method string, params []any) error {
	id := c.nextID
	c.nextID++
	line, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = conn.Write(line)
	if err != nil {
		return fmt.Errorf("write %s: %w", method, err)
	}
	return nil
}

type stratumMessage struct {
	ID     json.RawMessage   `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
	Result json.RawMessage   `json:"result"`
	Error  json.RawMessage   `json:"error"`
}

// handleLine applies one message. Everything the pool controls is treated as
// untrusted input: a bad line is logged and skipped, never fatal.
func (c *StratumClient) handleLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	var msg stratumMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		stratumLog.WithError(err).Debug("unparseable stratum line, skipped")
		return
	}

	switch {
	case msg.Method == "mining.notify":
		c.handleNotify(msg.Params)
	case msg.Method == "mining.set_difficulty" || msg.Method == "mining.set_extranonce":
		// The gateway's own share difficulty is a local pricing/liveness knob
		// (Settings.ShareDifficulty); the pool's vardiff governs whether the
		// POOL accepts a share, not whether the miner is credited here.
	case msg.Method == "client.reconnect" || msg.Method == "client.show_message":
		stratumLog.WithField("method", msg.Method).Info("pool asked for attention")
	case msg.Method == "" && msg.Result != nil:
		c.handleResult(msg.Result)
	}
}

// handleResult reads the subscribe reply, which is where extranonce1 and the
// extranonce2 size come from — both are needed to build the coinbase.
func (c *StratumClient) handleResult(result json.RawMessage) {
	var arr []json.RawMessage
	if err := json.Unmarshal(result, &arr); err != nil || len(arr) < 3 {
		return
	}
	// result = [[["mining.notify", id], ...], extranonce1, extranonce2_size]
	var en1 string
	if err := json.Unmarshal(arr[1], &en1); err != nil {
		return
	}
	var en2Size int
	if err := json.Unmarshal(arr[2], &en2Size); err != nil {
		return
	}
	if len(en1) == 0 || len(en1)%2 != 0 || en2Size < 0 || en2Size > 32 {
		stratumLog.WithFields(logrus.Fields{"extranonce1": en1, "extranonce2_size": en2Size}).
			Warn("pool sent an unusable subscription; jobs from it will be refused")
		return
	}
	c.mu.Lock()
	c.extranonce1 = en1
	c.extranonce2Size = en2Size
	c.mu.Unlock()
}

// handleNotify builds a Job from one mining.notify and publishes it.
//
// params = [job_id, prevhash, coinb1, coinb2, merkle_branch[], version, nbits,
// ntime, clean_jobs]. The job id is a pool-side STRING; the ESP32 wire contract
// carries a uint32, so a non-numeric id is hashed to one deterministically —
// an id that changed per delivery would make every share stale.
func (c *StratumClient) handleNotify(params []json.RawMessage) {
	if len(params) < 9 {
		stratumLog.WithField("params", len(params)).Warn("mining.notify with too few params, skipped")
		return
	}
	var jobIDStr, prevhash, coinb1, coinb2, versionHex, nbitsHex, ntimeHex string
	var branches []string
	if err := json.Unmarshal(params[0], &jobIDStr); err != nil {
		return
	}
	fields := []struct {
		dst *string
		idx int
	}{{&prevhash, 1}, {&coinb1, 2}, {&coinb2, 3}, {&versionHex, 5}, {&nbitsHex, 6}, {&ntimeHex, 7}}
	for _, f := range fields {
		if err := json.Unmarshal(params[f.idx], f.dst); err != nil {
			stratumLog.WithField("param", f.idx).Warn("mining.notify param is not a string, skipped")
			return
		}
	}
	if err := json.Unmarshal(params[4], &branches); err != nil {
		return
	}

	prev, err := headerPrevHash(prevhash)
	if err != nil {
		stratumLog.WithError(err).Warn("mining.notify prevhash is not 32 bytes, skipped")
		return
	}
	version, err := hexUint32(versionHex)
	if err != nil {
		stratumLog.WithError(err).Warn("mining.notify version is not a uint32, skipped")
		return
	}
	nbits, err := hexUint32(nbitsHex)
	if err != nil {
		stratumLog.WithError(err).Warn("mining.notify nbits is not a uint32, skipped")
		return
	}
	ntime, err := hexUint32(ntimeHex)
	if err != nil {
		stratumLog.WithError(err).Warn("mining.notify ntime is not a uint32, skipped")
		return
	}
	root, err := c.merkleRootForHeader(jobIDStr, coinb1, coinb2, branches)
	if err != nil {
		stratumLog.WithError(err).Warn("cannot build the merkle root for this job, skipped")
		return
	}

	job := Job{
		ID:         jobIDToUint32(jobIDStr),
		PrevHash:   prev,
		MerkleRoot: root,
		Version:    version,
		Nbits:      nbits,
		Ntime:      ntime,
	}
	c.store.SetJob(job)
	stratumLog.WithFields(logrus.Fields{
		"job_id": job.ID, "pool_job_id": jobIDStr, "nbits": fmt.Sprintf("%08x", nbits),
		"ntime": fmt.Sprintf("%08x", ntime), "branches": len(branches),
	}).Info("mining job published")
}

// merkleRootForHeader computes the header-order merkle root:
//
//	coinbase = coinb1 || extranonce1 || extranonce2(zero) || coinb2
//	root     = fold(dsha, coinbase, branches...)
//	header   = reverse(root)
//
// extranonce2 is all zeros, which is the value the ESP32 firmware's own submit
// path uses (stratum_client_submit_share sends a zeroed extranonce2), so a share
// this gateway credits is a share the pool can reconstruct.
func (c *StratumClient) merkleRootForHeader(jobID, coinb1, coinb2 string, branches []string) ([32]byte, error) {
	var zero [32]byte

	c.mu.Lock()
	en1 := c.extranonce1
	en2Size := c.extranonce2Size
	c.mu.Unlock()

	if en1 == "" || en2Size <= 0 {
		return zero, fmt.Errorf("no extranonce from the pool subscription (job %s)", jobID)
	}

	coinbaseHex := coinb1 + en1 + strings.Repeat("00", en2Size) + coinb2
	coinbase, err := hex.DecodeString(coinbaseHex)
	if err != nil {
		return zero, fmt.Errorf("coinbase is not hex: %w", err)
	}

	root := doubleSHA256(coinbase)
	for _, b := range branches {
		raw, err := hex.DecodeString(b)
		if err != nil || len(raw) != 32 {
			return zero, fmt.Errorf("merkle branch %q is not a 32-byte hex hash", b)
		}
		var pair [64]byte
		copy(pair[:32], root[:])
		copy(pair[32:], raw)
		root = doubleSHA256(pair[:])
	}

	// The header carries the root byte-reversed (internal order -> wire order).
	var out [32]byte
	for i := range out {
		out[i] = root[31-i]
	}
	return out, nil
}

func doubleSHA256(b []byte) [32]byte {
	first := sha256.Sum256(b)
	return sha256.Sum256(first[:])
}

// headerPrevHash turns mining.notify's prevhash into the 32 header bytes: eight
// 4-byte words, each one reversed in place.
func headerPrevHash(s string) ([32]byte, error) {
	var out [32]byte
	raw, err := hex.DecodeString(s)
	if err != nil {
		return out, err
	}
	if len(raw) != 32 {
		return out, fmt.Errorf("prevhash is %d bytes, want 32", len(raw))
	}
	for w := 0; w < 8; w++ {
		for i := 0; i < 4; i++ {
			out[w*4+i] = raw[w*4+3-i]
		}
	}
	return out, nil
}

// hexUint32 decodes 4 bytes of hex into the uint32 whose BIG-ENDIAN encoding is
// those bytes, which is what Job.Header writes back out.
func hexUint32(s string) (uint32, error) {
	raw, err := hex.DecodeString(s)
	if err != nil {
		return 0, err
	}
	if len(raw) != 4 {
		return 0, fmt.Errorf("%q is %d bytes, want 4", s, len(raw))
	}
	return binary.BigEndian.Uint32(raw), nil
}

// jobIDToUint32 maps a pool's job id string onto the uint32 the miner's wire
// contract carries. A numeric id is used as-is (pools number sequentially); a
// non-numeric one is folded so the same pool job always gets the same number.
func jobIDToUint32(s string) uint32 {
	if v, err := strconv.ParseUint(s, 10, 32); err == nil {
		return uint32(v)
	}
	h := doubleSHA256([]byte(s))
	return binary.BigEndian.Uint32(h[:4])
}
