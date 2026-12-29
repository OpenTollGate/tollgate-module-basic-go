package mining

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"strings"
	"sync"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

// Stratum V1 message shapes. The proxy is deliberately transparent: it parses
// only the fields required for local share validation/accounting and forwards
// every line unchanged in both directions.
type stratumMessage struct {
	ID     json.RawMessage   `json:"id,omitempty"`
	Method string            `json:"method,omitempty"`
	Params []json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage   `json:"result,omitempty"`
	Error  json.RawMessage   `json:"error,omitempty"`
}

type sv1Job struct {
	ID           string
	PrevHash     string
	Coinb1       string
	Coinb2       string
	MerkleBranch []string
	Version      string
	Nbits        string
	Ntime        string
}

type sv1PendingSubmit struct {
	valid      bool
	difficulty float64
}

type sv1Session struct {
	backend  *StratumV1Backend
	client   net.Conn
	upstream net.Conn
	ip       string
	mac      string

	mu              sync.Mutex
	extranonce1     string
	extranonce2Size int
	difficulty      float64
	jobs            map[string]*sv1Job
	pending         map[string]*sv1PendingSubmit
	seen            map[string]struct{}
}

// StratumV1Backend is the pure-Go Stratum V1 proxy and local credit meter.
type StratumV1Backend struct {
	cfg     config_manager.MiningConfig
	opts    Options
	ledger  *Ledger
	stats   statsCounters
	mu      sync.Mutex
	ln      net.Listener
	conns   map[net.Conn]struct{}
	stopped bool
	stop    *closeOnce
	wg      sync.WaitGroup
}

func newStratumV1Backend(cfg config_manager.MiningConfig, opts Options) *StratumV1Backend {
	return &StratumV1Backend{
		cfg:    cfg,
		opts:   opts,
		ledger: NewLedger(cfg.StratumV1, opts.Creditor),
		conns:  make(map[net.Conn]struct{}),
		stop:   newCloseOnce(),
	}
}

// Start binds the proxy listener and launches the accept loop. It returns once
// the listener is bound; an empty upstream_pool is rejected by ValidateConfig.
func (b *StratumV1Backend) Start(ctx context.Context) error {
	addr := fmt.Sprintf(":%d", b.cfg.ListenPort)
	ln, err := b.opts.listen()("tcp", addr)
	if err != nil {
		return fmt.Errorf("mining stratum_v1 listen %s: %w", addr, err)
	}
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		ln.Close()
		return errors.New("mining stratum_v1 backend already stopped")
	}
	b.ln = ln
	b.mu.Unlock()

	b.wg.Add(1)
	go b.acceptLoop()
	if ctx != nil {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			select {
			case <-ctx.Done():
				_ = b.Stop()
			case <-b.stop.ch:
			}
		}()
	}
	return nil
}

// Addr returns the bound listener address (useful when ListenPort=0 in tests).
func (b *StratumV1Backend) Addr() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ln == nil {
		return ""
	}
	return b.ln.Addr().String()
}

func (b *StratumV1Backend) acceptLoop() {
	defer b.wg.Done()
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			if b.stop.closed() {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Temporary() {
				continue
			}
			log.Printf("mining stratum_v1 accept: %v", err)
			return
		}
		b.mu.Lock()
		if b.stopped {
			b.mu.Unlock()
			conn.Close()
			return
		}
		b.conns[conn] = struct{}{}
		b.mu.Unlock()
		b.stats.connections.Add(1)
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.handleConn(conn)
		}()
	}
}

func (b *StratumV1Backend) handleConn(client net.Conn) {
	fail := func(err error) {
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && !b.stop.closed() {
			log.Printf("mining stratum_v1 connection: %v", err)
		}
	}
	defer func() {
		client.Close()
		b.mu.Lock()
		delete(b.conns, client)
		b.mu.Unlock()
	}()

	ip := ""
	if addr, ok := client.RemoteAddr().(*net.TCPAddr); ok && addr != nil {
		ip = addr.IP.String()
	}
	mac := ""
	if ip != "" {
		mac = resolveClientMAC(b.opts.resolver(), "", ip)
	}

	upstream, err := b.opts.dial()("tcp", b.cfg.UpstreamPool)
	if err != nil {
		fail(fmt.Errorf("dial upstream pool %s: %w", b.cfg.UpstreamPool, err))
		return
	}
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		upstream.Close()
		return
	}
	b.conns[upstream] = struct{}{}
	b.mu.Unlock()
	defer func() {
		upstream.Close()
		b.mu.Lock()
		delete(b.conns, upstream)
		b.mu.Unlock()
	}()

	sess := &sv1Session{
		backend:    b,
		client:     client,
		upstream:   upstream,
		ip:         ip,
		mac:        mac,
		difficulty: 1.0,
		jobs:       make(map[string]*sv1Job),
		pending:    make(map[string]*sv1PendingSubmit),
		seen:       make(map[string]struct{}),
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := b.pumpClientToUpstream(sess); err != nil {
			fail(err)
		}
		client.Close()
		upstream.Close()
	}()
	go func() {
		defer wg.Done()
		if err := b.pumpUpstreamToClient(sess); err != nil {
			fail(err)
		}
		client.Close()
		upstream.Close()
	}()
	wg.Wait()
}

func (b *StratumV1Backend) pumpClientToUpstream(sess *sv1Session) error {
	scanner := bufio.NewScanner(sess.client)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		var msg stratumMessage
		if err := json.Unmarshal([]byte(line), &msg); err == nil && msg.Method == "mining.submit" {
			sess.noteSubmit(msg)
		}
		if _, err := io.WriteString(sess.upstream, line+"\n"); err != nil {
			return fmt.Errorf("forward to upstream: %w", err)
		}
	}
	return scanner.Err()
}

func (b *StratumV1Backend) pumpUpstreamToClient(sess *sv1Session) error {
	scanner := bufio.NewScanner(sess.upstream)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		var msg stratumMessage
		if err := json.Unmarshal([]byte(line), &msg); err == nil {
			sess.noteServerMessage(msg)
		}
		if _, err := io.WriteString(sess.client, line+"\n"); err != nil {
			return fmt.Errorf("forward to client: %w", err)
		}
	}
	return scanner.Err()
}

func (s *sv1Session) currentDifficultyLocked() float64 {
	if s.difficulty <= 0 {
		return 1.0
	}
	return s.difficulty
}

func (s *sv1Session) noteSubmit(msg stratumMessage) {
	b := s.backend
	b.stats.submits.Add(1)
	if len(msg.Params) < 5 {
		b.stats.invalid.Add(1)
		s.registerPending(msg.ID, false, 1.0)
		return
	}
	var worker, jobID, ex2, ntime, nonce string
	for i, dst := range []*string{&worker, &jobID, &ex2, &ntime, &nonce} {
		if err := json.Unmarshal(msg.Params[i], dst); err != nil {
			b.stats.invalid.Add(1)
			s.registerPending(msg.ID, false, 1.0)
			return
		}
	}

	s.mu.Lock()
	difficulty := s.currentDifficultyLocked()
	job := s.jobs[jobID]
	ex1 := s.extranonce1
	ex2Size := s.extranonce2Size
	dedupeKey := strings.Join([]string{worker, jobID, ex2, ntime, nonce}, "|")
	if _, dup := s.seen[dedupeKey]; dup {
		s.mu.Unlock()
		b.stats.duplicate.Add(1)
		s.registerPending(msg.ID, false, difficulty)
		return
	}
	if len(s.seen) > 100000 {
		// Bound replay-tracking memory on a long-lived router.
		s.seen = make(map[string]struct{})
	}
	s.seen[dedupeKey] = struct{}{}
	s.mu.Unlock()

	valid := true
	if difficulty < s.backend.cfg.StratumV1.MinShareDifficulty {
		valid = false
	}
	if valid && s.backend.cfg.StratumV1.ValidateShares {
		if err := validateSV1Share(job, ex1, ex2Size, ex2, ntime, nonce, difficulty); err != nil {
			valid = false
		}
	}
	if !valid {
		b.stats.invalid.Add(1)
	}
	s.registerPending(msg.ID, valid, difficulty)
}

func (s *sv1Session) registerPending(rawID json.RawMessage, valid bool, difficulty float64) {
	key := idKey(rawID)
	if key == "" {
		return
	}
	s.mu.Lock()
	s.pending[key] = &sv1PendingSubmit{valid: valid, difficulty: difficulty}
	s.mu.Unlock()
}

func (s *sv1Session) noteServerMessage(msg stratumMessage) {
	b := s.backend
	switch msg.Method {
	case "mining.set_difficulty":
		if len(msg.Params) > 0 {
			var d float64
			if err := json.Unmarshal(msg.Params[0], &d); err == nil && d > 0 {
				s.mu.Lock()
				s.difficulty = d
				s.mu.Unlock()
			}
		}
		return
	case "mining.notify":
		job, clean, ok := parseNotifyJob(msg.Params)
		if !ok {
			return
		}
		s.mu.Lock()
		if clean {
			s.jobs = make(map[string]*sv1Job)
		}
		s.jobs[job.ID] = job
		s.mu.Unlock()
		return
	}

	// A subscribe response carries extranonce1 and extranonce2_size:
	//   [[["mining.set_difficulty", "..."], ...], "<extranonce1>", 4]
	if len(msg.Result) > 0 {
		var arr []json.RawMessage
		if json.Unmarshal(msg.Result, &arr) == nil && len(arr) >= 3 {
			var ex1 string
			var size int
			if json.Unmarshal(arr[1], &ex1) == nil && json.Unmarshal(arr[2], &size) == nil && ex1 != "" && size > 0 {
				s.mu.Lock()
				s.extranonce1 = ex1
				s.extranonce2Size = size
				s.mu.Unlock()
			}
		}
	}

	key := idKey(msg.ID)
	if key == "" {
		return
	}
	s.mu.Lock()
	pending, ok := s.pending[key]
	if ok {
		delete(s.pending, key)
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	accepted := false
	var result bool
	if len(msg.Result) > 0 && json.Unmarshal(msg.Result, &result) == nil && result {
		accepted = true
	}
	if !accepted || (len(msg.Error) > 0 && string(msg.Error) != "null") {
		b.stats.rejected.Add(1)
		return
	}
	b.stats.accepted.Add(1)
	if !pending.valid {
		return
	}
	s.creditAcceptedShare(pending.difficulty)
}

func (s *sv1Session) creditAcceptedShare(difficulty float64) {
	b := s.backend
	mac := s.mac
	if mac == "" {
		mac = resolveClientMAC(b.opts.resolver(), "", s.ip)
	}
	if mac == "" {
		return
	}
	bytes, millis, credited, err := b.ledger.Apply(mac, difficulty)
	if err != nil {
		log.Printf("mining stratum_v1 credit %s: %v", mac, err)
		return
	}
	if !credited {
		return
	}
	b.stats.credited.Add(1)
	b.stats.creditedBytes.Add(bytes)
	b.stats.creditedMillis.Add(millis)
}

func (b *StratumV1Backend) Stop() error {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return nil
	}
	b.stopped = true
	ln := b.ln
	conns := make([]net.Conn, 0, len(b.conns))
	for c := range b.conns {
		conns = append(conns, c)
	}
	b.mu.Unlock()
	b.stop.close()
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	b.wg.Wait()
	return nil
}

func (b *StratumV1Backend) Stats() Stats { return b.stats.snapshot() }

func idKey(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	return s
}

func parseNotifyJob(params []json.RawMessage) (*sv1Job, bool, bool) {
	if len(params) < 9 {
		return nil, false, false
	}
	var id, prev, coinb1, coinb2, version, nbits, ntime string
	var branches []string
	var clean bool
	if json.Unmarshal(params[0], &id) != nil ||
		json.Unmarshal(params[1], &prev) != nil ||
		json.Unmarshal(params[2], &coinb1) != nil ||
		json.Unmarshal(params[3], &coinb2) != nil ||
		json.Unmarshal(params[4], &branches) != nil ||
		json.Unmarshal(params[5], &version) != nil ||
		json.Unmarshal(params[6], &nbits) != nil ||
		json.Unmarshal(params[7], &ntime) != nil {
		return nil, false, false
	}
	_ = json.Unmarshal(params[8], &clean)
	return &sv1Job{
		ID: id, PrevHash: prev, Coinb1: coinb1, Coinb2: coinb2,
		MerkleBranch: branches, Version: version, Nbits: nbits, Ntime: ntime,
	}, clean, true
}

func decodeHexField(name, value string, wantBytes int) ([]byte, error) {
	b, err := hex.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid hex: %w", name, err)
	}
	if wantBytes > 0 && len(b) != wantBytes {
		return nil, fmt.Errorf("%s: decoded %d bytes, want %d", name, len(b), wantBytes)
	}
	return b, nil
}

func reverseBytes(in []byte) []byte {
	out := make([]byte, len(in))
	for i := range in {
		out[i] = in[len(in)-1-i]
	}
	return out
}

func sha256d(data []byte) []byte {
	first := sha256.Sum256(data)
	second := sha256.Sum256(first[:])
	return second[:]
}

var diff1Target = func() *big.Int {
	v, ok := new(big.Int).SetString("00000000ffff0000000000000000000000000000000000000000000000000000", 16)
	if !ok {
		panic("invalid diff1 target")
	}
	return v
}()

// validateSV1Share reconstructs the 80-byte block header from the tracked
// mining.notify job, the subscribe extranonce1 and the submit fields, then
// checks the double-SHA256 hash against the target implied by the current
// share difficulty. It is pure and deterministic so the arithmetic can be
// tested without a pool or a router.
func validateSV1Share(job *sv1Job, extranonce1 string, extranonce2Size int, extranonce2, ntime, nonce string, difficulty float64) error {
	if job == nil {
		return errors.New("unknown job id")
	}
	if extranonce1 == "" || extranonce2Size <= 0 {
		return errors.New("subscribe response has not provided extranonce state")
	}
	if difficulty <= 0 {
		return errors.New("non-positive share difficulty")
	}
	if _, err := decodeHexField("extranonce1", extranonce1, 0); err != nil {
		return err
	}
	ex2, err := decodeHexField("extranonce2", extranonce2, extranonce2Size)
	if err != nil {
		return err
	}
	ex1, err := decodeHexField("extranonce1", extranonce1, 0)
	if err != nil {
		return err
	}
	coinb1, err := decodeHexField("coinb1", job.Coinb1, 0)
	if err != nil {
		return err
	}
	coinb2, err := decodeHexField("coinb2", job.Coinb2, 0)
	if err != nil {
		return err
	}
	coinbase := make([]byte, 0, len(coinb1)+len(ex1)+len(ex2)+len(coinb2))
	coinbase = append(coinbase, coinb1...)
	coinbase = append(coinbase, ex1...)
	coinbase = append(coinbase, ex2...)
	coinbase = append(coinbase, coinb2...)
	merkle := sha256d(coinbase)
	for _, branchHex := range job.MerkleBranch {
		branch, err := decodeHexField("merkle_branch", branchHex, 32)
		if err != nil {
			return err
		}
		merkle = sha256d(append(append([]byte{}, merkle...), branch...))
	}

	prevHash, err := decodeHexField("prevhash", job.PrevHash, 32)
	if err != nil {
		return err
	}
	versionBytes, err := decodeHexField("version", job.Version, 4)
	if err != nil {
		return err
	}
	nbitsBytes, err := decodeHexField("nbits", job.Nbits, 4)
	if err != nil {
		return err
	}
	ntimeBytes, err := decodeHexField("ntime", ntime, 4)
	if err != nil {
		return err
	}
	nonceBytes, err := decodeHexField("nonce", nonce, 4)
	if err != nil {
		return err
	}

	header := make([]byte, 0, 80)
	header = append(header, reverseBytes(versionBytes)...)
	header = append(header, prevHash...)
	header = append(header, merkle...)
	header = append(header, reverseBytes(ntimeBytes)...)
	header = append(header, reverseBytes(nbitsBytes)...)
	header = append(header, reverseBytes(nonceBytes)...)
	if len(header) != 80 {
		return fmt.Errorf("constructed header length %d, want 80", len(header))
	}

	hash := sha256d(header)
	hashInt := new(big.Int).SetBytes(reverseBytes(hash))
	targetFloat := new(big.Float).SetPrec(256).Quo(
		new(big.Float).SetPrec(256).SetInt(diff1Target),
		new(big.Float).SetPrec(256).SetFloat64(difficulty),
	)
	target, _ := targetFloat.Int(nil)
	if hashInt.Cmp(target) > 0 {
		return fmt.Errorf("share hash does not meet difficulty %g", difficulty)
	}
	return nil
}

// parseUint32Hex decodes an 8-char big-endian hex uint32 to its little-endian
// bytes (exposed for tests/debugging).
func parseUint32HexLE(s string) ([]byte, error) {
	b, err := decodeHexField("uint32", s, 4)
	if err != nil {
		return nil, err
	}
	return reverseBytes(b), nil
}

// ParseStratumDifficulty is a tiny helper used by tests and operators to
// convert a difficulty float to the target integer.
func ParseStratumDifficulty(d float64) (*big.Int, error) {
	if d <= 0 {
		return nil, errors.New("difficulty must be positive")
	}
	f := new(big.Float).SetPrec(256).Quo(
		new(big.Float).SetPrec(256).SetInt(diff1Target),
		new(big.Float).SetPrec(256).SetFloat64(d),
	)
	i, _ := f.Int(nil)
	return i, nil
}
