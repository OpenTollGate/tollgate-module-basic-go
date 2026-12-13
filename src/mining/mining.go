// Package mining serves the ESP32 miner wire contract on a Go gateway.
//
// WHY THIS PACKAGE EXISTS: an ESP32 running the tollgate firmware can already
// mine through another ESP32, because that firmware serves GET /mining/job and
// POST /mining/share from main/tollgate_api.c. A Go gateway (this module) served
// neither, so an ESP32 pointed at it could not pay for access by hashing. This
// package mirrors the firmware's wire contract exactly — same paths, same
// status codes, same error strings, same "accepted shares buy time" semantics —
// so one client image talks to either kind of gateway.
//
// The contract, read off main/tollgate_api.c (api_get_mining_job,
// api_post_mining_share) and main/remote_miner.c (the client half):
//
//	GET /mining/job -> 200 {"job_id","prevhash","merkle_root","version",
//	                        "nbits","ntime","hashprice"}
//	                   503 {"error":"no job"}          when nothing is served
//	POST /mining/share {"job_id","nonce","ntime","version"} -> 200
//	                   {"accepted":bool,"hashrate_ghs":double}
//	                   400 {"error":"invalid body"}   len 0 or > 512
//	                   400 {"error":"invalid json"}   unparseable body
//	                   400 {"error":"missing fields"} any of the four absent
//	                   400 {"error":"stale job"}      job_id != current job
//
// Two things this package deliberately does NOT do: it never invents a job
// (the store starts empty and GET answers 503 until something calls SetJob),
// and it never credits a share it did not verify against the share target.
package mining

import (
	"crypto/sha256"
	"math"
	"sync"
	"time"
)

// MaxShareBodyBytes is the firmware's body ceiling for POST /mining/share
// (main/tollgate_api.c: `content_len <= 0 || content_len > 512`). A larger body
// is refused before it is parsed, exactly as it is there.
const MaxShareBodyBytes = 512

// MetricMilliseconds is the quota metric a mining credit is denominated in.
//
// The firmware's share handler always calls
// tollgate_core_mining_shares_to_allotment_ms and creates a millisecond session,
// even on a bytes-metered gate, so a mining session is a `milliseconds` session
// on both sides. Crediting bytes here instead would make the two gateways
// incomparable for a client that can talk to both.
const MetricMilliseconds = "milliseconds"

// DefaultStepMs is the millisecond step a mining credit is sized against when
// the operator has not set one. It is the firmware's own fallback
// (components/tollgate_core/src/tollgate_core.c: `step_ms ... : 60000`).
const DefaultStepMs uint64 = 60000

// defaultShareDifficulty is the share target's difficulty when the operator has
// not set one: the firmware's stratum proxy default (`s_difficulty = 1.0`).
const defaultShareDifficulty = 1.0

// blockSubsidySats and blocksPerDay are the firmware's hashprice constants
// (components/tollgate_core/src/tollgate_core_mining.h). They are copied, not
// configurable, because the number a gateway quotes as `hashprice` has to mean
// the same thing as the number the firmware quotes.
const (
	blockSubsidySats = 312500000.0
	blocksPerDay     = 144.0
	pdiffMax         = 0x00000000FFFF0000
)

// Job is one unit of work, in the firmware's stratum_job_t shape.
//
// PrevHash and MerkleRoot are the raw 32 bytes the firmware carries (it hex
// encodes them for /mining/job and the miner decodes them again). Keeping them
// as bytes here means the header the gateway hashes and the header the miner
// hashes are built from the same fields, in the same order.
type Job struct {
	ID         uint32
	PrevHash   [32]byte
	MerkleRoot [32]byte
	Version    uint32
	Nbits      uint32
	Ntime      uint32
}

// Header packs the 80-byte block header the firmware mines on
// (tollgate_core_stratum_proxy.c: build_header — every field big-endian, in
// Bitcoin wire order).
func (j Job) Header(nonce, ntime, version uint32) [80]byte {
	var h [80]byte
	putBE32(h[0:4], version)
	copy(h[4:36], j.PrevHash[:])
	copy(h[36:68], j.MerkleRoot[:])
	putBE32(h[68:72], ntime)
	putBE32(h[72:76], j.Nbits)
	putBE32(h[76:80], nonce)
	return h
}

func putBE32(dst []byte, v uint32) {
	dst[0] = byte(v >> 24)
	dst[1] = byte(v >> 16)
	dst[2] = byte(v >> 8)
	dst[3] = byte(v)
}

// Store holds the job currently on offer. It is the "job source" seam: nothing
// in this package decides where a job comes from, and a caller that never calls
// SetJob leaves the gateway answering 503 {"error":"no job"} — the same state a
// freshly booted ESP32 is in before its stratum upstream delivers one.
//
// It is safe for concurrent use because the HTTP handlers read it per request
// while an upstream (or an operator tool) writes it.
type Store struct {
	mu  sync.RWMutex
	job *Job
}

// NewStore returns an empty store: no job is on offer until SetJob is called.
func NewStore() *Store { return &Store{} }

// SetJob makes j the current job. The caller owns the id: a job id that changes
// on every share is the firmware's own "stale job" test, so re-using an id for
// new work would let a miner's old share be counted twice.
func (s *Store) SetJob(j Job) {
	s.mu.Lock()
	cp := j
	s.job = &cp
	s.mu.Unlock()
}

// ClearJob withdraws the current job, returning the gateway to 503.
func (s *Store) ClearJob() {
	s.mu.Lock()
	s.job = nil
	s.mu.Unlock()
}

// CurrentJob returns the job on offer, or ok=false when none is.
func (s *Store) CurrentJob() (Job, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.job == nil {
		return Job{}, false
	}
	return *s.job, true
}

// Settings is the pricing a share is credited at. It is read per request (see
// Service.Settings) so a config reload or a price change takes effect without a
// restart, the way every other route in this module reads live config.
type Settings struct {
	// PricePerStep is the gate's price in sats per step (config: the first
	// accepted mint's price_per_step, the same field the advert publishes).
	PricePerStep uint64
	// StepMs is the millisecond step mining credit is sized against
	// (config: mining.step_ms, firmware fallback 60000).
	StepMs uint64
	// ShareDifficulty is the share target's difficulty — the vardiff knob the
	// firmware's stratum proxy calls s_difficulty. A share whose double-SHA256
	// does not meet this target is answered accepted:false and credits nothing.
	ShareDifficulty float64
	// HashpriceSatsPerGhsDay overrides the hashprice quoted in /mining/job and
	// used for crediting. Zero means "derive it from the job's nbits", which is
	// what the firmware does (calc_hashprice) unless the platform overrides it
	// (calc_hashprice_override).
	HashpriceSatsPerGhsDay float64
}

func (s Settings) withDefaults() Settings {
	if s.StepMs == 0 {
		s.StepMs = DefaultStepMs
	}
	if s.ShareDifficulty <= 0 {
		s.ShareDifficulty = defaultShareDifficulty
	}
	return s
}

// NbitsToDifficulty converts a compact target to Bitcoin difficulty.
//
// The firmware's tollgate_core_mining_nbits_to_difficulty shifts a uint64 left by
// 8*(exponent-3) octets, which for any real nbits (exponent 0x1c-0x1d, i.e. a
// 208-bit shift) is undefined behaviour in C and yields a garbage difficulty —
// and therefore a garbage hashprice. This function does the conversion the
// definition calls for instead of reproducing that; the wire contract is
// unchanged either way, because `hashprice` is only ever read as a number.
//
// difficulty = (0xFFFF * 2^208) / (mantissa * 256^(exponent-3)), i.e. the
// genesis target divided by this one. The exponent is applied to a float64
// rather than to a uint64 so a 208-bit target is representable at all.
func NbitsToDifficulty(nbits uint32) float64 {
	if nbits == 0 {
		return 0
	}
	exponent := int((nbits >> 24) & 0xFF)
	mantissa := float64(nbits & 0x007FFFFF)
	if mantissa == 0 {
		return 0
	}
	// 0xFFFF * 2^208 is the difficulty-1 target; dividing the two targets is
	// dividing the mantissas and the powers of 256 apart.
	shift := 208.0 - 8.0*float64(exponent-3)
	diff := 0xFFFF * math.Pow(2, shift) / mantissa
	if math.IsInf(diff, 0) || math.IsNaN(diff) || diff <= 0 {
		return 0
	}
	return diff
}

// HashpriceFromNbits is the firmware's calc_hashprice: sats per GH/s per day at
// the network difficulty implied by nbits.
func HashpriceFromNbits(nbits uint32) float64 {
	diff := NbitsToDifficulty(nbits)
	if diff <= 0 {
		return 0
	}
	// Expected hashes per block divided by the 600-second block interval
	// gives hashes per SECOND. Hashprice is sats per GH/s per DAY.
	networkHashrateTh := diff * 4294967296.0 / 600.0 / 1e12
	if networkHashrateTh <= 0 {
		return 0
	}
	dailySats := blockSubsidySats * blocksPerDay
	return dailySats / networkHashrateTh / 1000.0
}

// SharesToAllotmentMs is a line-for-line mirror of
// tollgate_core_mining_shares_to_allotment_ms (components/tollgate_core/src/
// tollgate_core_mining.c). It answers "how much access has this client's
// measured hashrate earned at this hashprice?" and returns 0 when any input
// makes the question meaningless — hashrate, hashprice or price <= 0.
//
// The 1 ms floor is the firmware's too: a share that earns "less than a
// millisecond" earns a millisecond, not nothing, because a credit of zero is
// indistinguishable from a refusal.
func SharesToAllotmentMs(hashrateGhs, hashprice float64, pricePerStep, stepMs uint64) uint64 {
	if hashrateGhs <= 0 || hashprice <= 0 || pricePerStep == 0 || stepMs == 0 {
		return 0
	}
	satsPerMs := hashrateGhs * hashprice / 86400000.0
	stepsEarned := satsPerMs * float64(stepMs) / float64(pricePerStep)
	allotment := uint64(stepsEarned * float64(stepMs))
	if allotment == 0 {
		return 1
	}
	return allotment
}

// targetFromDifficulty builds the 32-byte big-endian target the firmware's
// stratum proxy derives from its vardiff (build_target_from_difficulty in
// tollgate_core_stratum_proxy.c): target = 0x00000000FFFF0000 / difficulty,
// written at the TOP of the 256-bit field and zero padded below.
//
// Two places where a faithful copy would be broken, and this is intentionally
// correct instead:
//
//   - The firmware computes the quotient in a uint64. A difficulty below ~1
//     makes 0xFFFF0000/diff exceed 2^32, so the shifted target is wider than
//     256 bits and EVERY hash meets it; the C cast then wraps rather than
//     saturating. Here that case saturates to an all-0xFF target, which is the
//     same answer (everything passes) without the undefined conversion.
//   - For difficulty above 0xFFFF0000 the firmware writes 0xFF into byte 7 and
//     zeros the rest, which is LARGER than the difficulty-1 target. Here that
//     case becomes the smallest target, which is what "harder than any real
//     share" means.
func targetFromDifficulty(diff float64) [32]byte {
	var t [32]byte
	if diff <= 0 {
		for i := range t {
			t[i] = 0xFF
		}
		return t
	}
	if diff > pdiffMax {
		t[31] = 1
		return t
	}
	quotient := float64(pdiffMax) / diff
	if quotient >= 1<<32 {
		// A target wider than 256 bits: nothing is excluded.
		for i := range t {
			t[i] = 0xFF
		}
		return t
	}
	v := uint64(quotient)
	if v == 0 {
		v = 1
	}
	for i := 0; i < 8 && v > 0; i++ {
		t[7-i] = byte(v & 0xFF)
		v >>= 8
	}
	return t
}

// MeetsTarget reports whether a share's double-SHA256 meets the target, using
// the firmware's comparison (check_pow in tollgate_core_stratum_proxy.c): the
// hash is byte-reversed to big-endian and compared lexicographically, and a
// hash equal to the target passes.
func MeetsTarget(header [80]byte, target [32]byte) bool {
	first := sha256.Sum256(header[:])
	second := sha256.Sum256(first[:])
	for i := 0; i < 32; i++ {
		h := second[31-i]
		switch {
		case h < target[i]:
			return true
		case h > target[i]:
			return false
		}
	}
	return true
}

// MinerStats is one client's measured hashrate state, in the firmware's
// tollgate_mining_client_stats_t shape. Only what the HTTP contract exposes is
// exported here; the share counters are internal to Update.
//
// The fields are written under MemoryStats.mu and only ever read from a
// snapshot (Lookup returns a copy), so HashrateGhs is safe on one.
type MinerStats struct {
	sharesAccepted uint64
	sharesRejected uint64
	firstShareAt   time.Time
	lastShareAt    time.Time
	hashrateGhs    float64
}

func (s *MinerStats) update(difficulty float64, accepted bool, now time.Time) {
	if s.firstShareAt.IsZero() {
		s.firstShareAt = now
	}
	s.lastShareAt = now
	if accepted {
		s.sharesAccepted++
	} else {
		s.sharesRejected++
	}
	window := s.lastShareAt.Sub(s.firstShareAt)
	if window < time.Second {
		window = time.Second
	}
	sharesPerS := float64(s.sharesAccepted) / window.Seconds()
	diff := difficulty
	if diff <= 0 {
		diff = 1
	}
	s.hashrateGhs = sharesPerS * diff * 4294967296.0 / 1e9
	if math.IsNaN(s.hashrateGhs) || math.IsInf(s.hashrateGhs, 0) {
		s.hashrateGhs = 0
	}
}

// HashrateGhs is the client's measured hashrate, the number POST /mining/share
// echoes back.
func (s *MinerStats) HashrateGhs() float64 { return s.hashrateGhs }

// StatsSource is the per-client hashrate ledger. The gateway keeps one per
// client address (the firmware keys on the client IP); nothing else in the
// module measures mined hashrate, so this is new state rather than a reuse.
type StatsSource interface {
	// Update records a share for client and returns the client's state after
	// the update. It must never return nil.
	Update(client string, difficulty float64, accepted bool) *MinerStats

	// NoteUnattributed records a share that could not be attributed to a client.
	// It still counts toward the gateway totals so a replay stays observable on
	// a target where client identification is unavailable.
	NoteUnattributed(accepted bool)
}

// Clock is the time seam. The firmware measures its hashrate window on
// xTaskGetTickCount; a gateway uses the wall clock, and a test needs to move it.
type Clock func() time.Time

// MemoryStats is the default StatsSource: an in-memory, mutex-guarded map.
type MemoryStats struct {
	mu      sync.Mutex
	clients map[string]*MinerStats
	clock   Clock

	// Gateway-wide tallies, separate from the per-client map. The firmware
	// reports these as proxy.total_accepted / total_rejected and the interop
	// suite reads them to decide whether a replayed share was credited twice -
	// a check that cannot be made at all without a running total, because one
	// client's hashrate looks the same whether it mined twice or was paid twice.
	totalShares   uint64
	totalAccepted uint64
	totalRejected uint64
}

// GatewayTotals is the running whole-gateway counter, the shape /mining/stats
// reports under "proxy".
type GatewayTotals struct {
	TotalShares   uint64
	TotalAccepted uint64
	TotalRejected uint64
	ActiveMiners  int
}

// Totals returns the gateway-wide tallies since start.
func (m *MemoryStats) Totals() GatewayTotals {
	m.mu.Lock()
	defer m.mu.Unlock()
	return GatewayTotals{
		TotalShares:   m.totalShares,
		TotalAccepted: m.totalAccepted,
		TotalRejected: m.totalRejected,
		ActiveMiners:  len(m.clients),
	}
}

// NewMemoryStats returns an empty per-client ledger.
func NewMemoryStats() *MemoryStats {
	return &MemoryStats{clients: make(map[string]*MinerStats), clock: time.Now}
}

// SetClock replaces the time source (tests only).
func (m *MemoryStats) SetClock(c Clock) { m.clock = c }

// Update implements StatsSource.
func (m *MemoryStats) Update(client string, difficulty float64, accepted bool) *MinerStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.clients[client]
	if !ok {
		st = &MinerStats{}
		m.clients[client] = st
	}
	now := time.Now()
	if m.clock != nil {
		now = m.clock()
	}
	st.update(difficulty, accepted, now)
	m.totalShares++
	if accepted {
		m.totalAccepted++
	} else {
		m.totalRejected++
	}
	return st
}

// NoteUnattributed implements StatsSource: count the share for the gateway
// totals without creating a client entry, because there is no client to credit
// and no hashrate to attribute.
func (m *MemoryStats) NoteUnattributed(accepted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.totalShares++
	if accepted {
		m.totalAccepted++
	} else {
		m.totalRejected++
	}
}

// Lookup returns a snapshot of the client's current state without recording a
// share, or nil when the client has never submitted one.
//
// It returns a COPY, not the live record. Handing out the shared pointer let a
// caller read hashrate fields while HandleShare was writing them — the race
// detector caught it once the replay guard made concurrent shares reach Update()
// together — and any caller holding it could mutate the ledger without the lock.
func (m *MemoryStats) Lookup(client string) *MinerStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.clients[client]
	if !ok {
		return nil
	}
	snapshot := *st
	return &snapshot
}

// Creditor grants access to a client. It is the seam onto the module's existing
// entitlement machinery: merchant.MerchantInterface.AddAllotment creates a
// session for the address when none exists and grows a live one otherwise
// (merchant/merchant.go), which is exactly the firmware's
// session_create/session_extend pair — with the same "never move the anchor of
// a live session" rule. It is an interface so this package can be tested
// without a wallet, and so a caller that has something better than AddAllotment
// can supply it.
type Creditor interface {
	AddAllotment(client, metric string, amount uint64) error
}

// CreditorFunc adapts a function to Creditor.
type CreditorFunc func(client, metric string, amount uint64) error

// AddAllotment implements Creditor.
func (f CreditorFunc) AddAllotment(client, metric string, amount uint64) error {
	return f(client, metric, amount)
}
