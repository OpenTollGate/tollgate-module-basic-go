package mining

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"

	"github.com/sirupsen/logrus"
)

// The HTTP surface: the two routes an ESP32 miner drives, byte-compatible with
// main/tollgate_api.c. Error bodies are written as literals because the client
// compares them field-for-field (main/remote_miner.c only reads the status
// code, but the interop test compares the body) and json.Encoder would append a
// newline the firmware never sends.

// ErrNoCreditor reports a Service constructed without a way to grant access.
// It is a programming error, not a request outcome: a gateway that answers
// accepted:true and credits nobody is worse than one that refuses to start.
var ErrNoCreditor = errors.New("mining: no Creditor configured: accepted shares could not grant access")

// miningLog is the HTTP surface's logger, the same logrus field convention the
// stratum side uses.
var miningLog = logrus.WithField("module", "mining.http")

// Service serves GET /mining/job and POST /mining/share.
//
// Four collaborators, all interfaces or functions so this package owns no
// policy: where jobs come from (store), how a client is named (Identify), what
// the gate charges (Settings), how measured hashrate is tracked (Stats), and how
// access is granted (Creditor). The firmware's equivalent is the tollgate_core
// module wired to the ESP32's session table; the shape is the same on purpose.
type Service struct {
	store    *Store
	stats    StatsSource
	creditor Creditor
	settings func() Settings
	identify func(*http.Request) (string, error)

	// seen tracks (job_id, nonce) already credited, so the same share cannot be
	// paid for twice. A stratum pool rejects a duplicate share for exactly this
	// reason; a gateway that does not is paying for work that was already paid.
	// The map is bounded by the job's lifetime: entries are dropped when the job
	// rotates, which is also when a share against the old job becomes stale.
	seen map[seenShare]bool
	mu   sync.Mutex

	// prunedJobID is the job the seen map currently describes. It lets the
	// handler notice a rotation once instead of scanning the map on every
	// share, which would be O(entries) per request on a router.
	prunedJobID uint32
}

// seenShare is the pair a miner resubmits to double-charge. The pool's share id
// is (job, extranonce2, ntime, nonce); extranonce2 is not part of this gateway's
// contract, so the pair that is actually observable is (job, nonce).
type seenShare struct {
	jobID uint32
	nonce uint32
}

// claimShare atomically records that key is being paid, and reports whether the
// caller may proceed. It is the whole replay guard: a share already claimed (or
// already credited) is refused, and no other goroutine can be in the middle of
// the same claim.
func (s *Service) claimShare(key seenShare) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[key] {
		return false
	}
	s.seen[key] = true
	return true
}

// releaseShare gives a claim back after a share was not credited, so the miner
// can retry it. Deleting an absent key is a no-op, which keeps the call site
// simple on paths that may or may not have claimed.
func (s *Service) releaseShare(key seenShare) {
	s.mu.Lock()
	delete(s.seen, key)
	s.mu.Unlock()
}

// pruneSeenFor drops every credited-share entry that does not belong to jobID
// and records jobID as the job the map now belongs to. It reports whether it
// pruned, so the caller can log a rotation once rather than once per share.
//
// The map's lifetime is one job. Once the pool rotates, a share against the old
// job is refused by the staleness check before the map is ever consulted, so an
// old entry can never be read again — it is pure memory growth. That matters on
// the target hardware: this runs on a router, the map is unbounded by design
// (one entry per credited share), and a gateway that mines for days would grow
// it monotonically. The comment on Service.seen always promised this pruning;
// it was never implemented.
//
// It is called with the job the handler has just confirmed is current, so an
// entry for the live job can never be dropped and a replay can never be paid
// twice by pruning at the wrong moment.
func (s *Service) pruneSeenFor(jobID uint32) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prunedJobID == jobID {
		return false
	}
	for key := range s.seen {
		if key.jobID != jobID {
			delete(s.seen, key)
		}
	}
	s.prunedJobID = jobID
	return true
}

// NewService wires a Service. store, stats, settings, identify and creditor are
// all required; a nil one is a wiring bug the constructor reports rather than a
// nil-panic at request time.
func NewService(store *Store, stats StatsSource, creditor Creditor, settings func() Settings, identify func(*http.Request) (string, error)) (*Service, error) {
	if store == nil || stats == nil || creditor == nil || settings == nil || identify == nil {
		return nil, ErrNoCreditor
	}
	return &Service{store: store, stats: stats, creditor: creditor, settings: settings,
		identify: identify, seen: make(map[seenShare]bool)}, nil
}

// jobResponse is the body of GET /mining/job, in the firmware's field order
// (api_get_mining_job: job_id, prevhash, merkle_root, version, nbits, ntime,
// hashprice).
type jobResponse struct {
	JobID      uint32  `json:"job_id"`
	PrevHash   string  `json:"prevhash"`
	MerkleRoot string  `json:"merkle_root"`
	Version    uint32  `json:"version"`
	Nbits      uint32  `json:"nbits"`
	Ntime      uint32  `json:"ntime"`
	Hashprice  float64 `json:"hashprice"`
}

// shareResponse is the body of POST /mining/share (api_post_mining_share).
type shareResponse struct {
	Accepted    bool    `json:"accepted"`
	HashrateGhs float64 `json:"hashrate_ghs"`
}

// shareRequest is one submitted share. Presence, not validity, is what the
// firmware checks (cJSON_GetObjectItem), so the fields are pointers and a body
// that carries a key with a non-numeric value is read as 0 — the same answer
// cJSON's valuedouble gives.
type shareRequest struct {
	JobID   *uint32
	Nonce   *uint32
	Ntime   *uint32
	Version *uint32
}

// HandleJob serves GET /mining/job.
func (s *Service) HandleJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	job, ok := s.store.CurrentJob()
	if !ok {
		writeLiteral(w, http.StatusServiceUnavailable, `{"error":"no job"}`)
		return
	}

	set := s.settings().withDefaults()
	hashprice := set.HashpriceSatsPerGhsDay
	if hashprice <= 0 {
		hashprice = HashpriceFromNbits(job.Nbits)
	}

	writeJSON(w, http.StatusOK, jobResponse{
		JobID:      job.ID,
		PrevHash:   hex.EncodeToString(job.PrevHash[:]),
		MerkleRoot: hex.EncodeToString(job.MerkleRoot[:]),
		Version:    job.Version,
		Nbits:      job.Nbits,
		Ntime:      job.Ntime,
		Hashprice:  hashprice,
	})
}

// HandleShare serves POST /mining/share.
//
// The order of the refusals is the firmware's, because a client that sends a
// 600-byte body of garbage has to be told "invalid body" and not "invalid
// json": size is checked before the body is read, parse before presence, and
// staleness last (a stale job id is only meaningful once the body is a share).
func (s *Service) HandleShare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	// 1. size: content_len <= 0 || content_len > 512 -> "invalid body".
	// A declared length is not trusted on its own: the body is read through a
	// limit so a lying Content-Length cannot stream past the ceiling.
	if r.ContentLength > MaxShareBodyBytes {
		writeLiteral(w, http.StatusBadRequest, `{"error":"invalid body"}`)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxShareBodyBytes+1))
	if err != nil {
		writeLiteral(w, http.StatusBadRequest, `{"error":"invalid body"}`)
		return
	}
	if len(body) == 0 || len(body) > MaxShareBodyBytes {
		writeLiteral(w, http.StatusBadRequest, `{"error":"invalid body"}`)
		return
	}

	// 2. parse.
	if !json.Valid(body) {
		writeLiteral(w, http.StatusBadRequest, `{"error":"invalid json"}`)
		return
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		// Valid JSON that is not an object (an array or a bare literal): cJSON's
		// GetObjectItem finds no keys in it, so the firmware's answer is the
		// missing-fields one, not a parse error.
		writeLiteral(w, http.StatusBadRequest, `{"error":"missing fields"}`)
		return
	}

	// 3. presence.
	req := shareRequest{
		JobID:   fieldPresent(raw, "job_id"),
		Nonce:   fieldPresent(raw, "nonce"),
		Ntime:   fieldPresent(raw, "ntime"),
		Version: fieldPresent(raw, "version"),
	}
	if req.JobID == nil || req.Nonce == nil || req.Ntime == nil || req.Version == nil {
		writeLiteral(w, http.StatusBadRequest, `{"error":"missing fields"}`)
		return
	}

	// 4. staleness.
	job, ok := s.store.CurrentJob()
	if !ok || job.ID != *req.JobID {
		writeLiteral(w, http.StatusBadRequest, `{"error":"stale job"}`)
		return
	}

	// 4b. the map now describes this job. A rotation makes every entry for the
	// previous job unreadable (the staleness check above refuses that job id
	// first), so they are dropped here rather than accumulating for the life of
	// the process.
	if s.pruneSeenFor(job.ID) {
		miningLog.WithField("job_id", job.ID).Debug("credited-share ledger pruned to the current job")
	}

	// 5. replay. A (job_id, nonce) pair already credited must not be paid again.
	// The contract allows exactly four 400 bodies, and a replay falls under the
	// stale-job one: the work the gateway is willing to pay for has moved on, and
	// this share belongs to work that was already settled. A fifth error string
	// would make an ESP32 client unable to tell a duplicate from a bug, and the
	// interop suite asserts the exact set.
	//
	// The share is CLAIMED here, before any work is done, and the claim is
	// rolled back on every path that does not credit it. Checking and marking in
	// one locked step is what makes the refusal atomic: reading the map, dropping
	// the lock, verifying, and re-locking to mark let two duplicates that arrived
	// together both pass the check and both get paid. The ESP32 firmware retries
	// a share whenever a response is lost, and a flaky link makes that retry
	// overlap the original rather than follow it, so the window is not academic.
	//
	// Only a CREDITED share keeps its claim: a rejected share is released again
	// so a miner that fixed its ntime or difficulty can retry it.
	key := seenShare{jobID: *req.JobID, nonce: *req.Nonce}
	if !s.claimShare(key) {
		writeLiteral(w, http.StatusBadRequest, `{"error":"stale job"}`)
		return
	}

	// 5. the share itself. A share that does not meet the target is a 200 with
	// accepted:false (the firmware's "low difficulty" path): the request was
	// well-formed and it is the client's work that was insufficient, so it is
	// not an HTTP error and nothing is credited for it.
	//
	// accepted is what the CLIENT is told; credit is what is granted. They
	// differ only when the gateway cannot grant — an unresolvable client or a
	// failing credit — and in that case the client is told so with a non-200,
	// because "accepted" means "this share bought you access".
	set := s.settings().withDefaults()
	shareValid := MeetsTarget(job.Header(*req.Nonce, *req.Ntime, *req.Version), targetFromDifficulty(set.ShareDifficulty))

	// Identity is the module's socket-resolved client, not a body field: the
	// firmware keys sessions on the peer IP, and this module keys them on the
	// DHCP-resolved MAC of that same peer. An unresolvable peer has no session
	// to credit, so an accepted share from one is refused explicitly rather than
	// credited to "" — the one refusal this route has that the firmware does
	// not, because the firmware's session key (an int) always exists.
	client, idErr := s.identify(r)
	if shareValid && idErr != nil {
		s.releaseShare(key)
		writeLiteral(w, http.StatusBadRequest, `{"error":"unknown client"}`)
		return
	}

	var stats *MinerStats
	if idErr == nil {
		// One Update per share, accepted or not, exactly like
		// tollgate_core_mining_update_hashrate(client_ip, accepted): a miner's
		// measured hashrate must not be inflated by counting only the shares
		// that happened to pass.
		stats = s.stats.Update(client, set.ShareDifficulty, shareValid)
	} else {
		// The share could not be attributed to a client, so it credits nothing -
		// but it still counts as a share. Leaving it out of the gateway total
		// would make a replayed share invisible on any target where identify
		// fails (a non-OpenWrt host has no ARP table to resolve a MAC from), and
		// the replay check would then pass by having nothing to observe.
		s.stats.NoteUnattributed(shareValid)
	}

	if shareValid && stats != nil {
		hashprice := set.HashpriceSatsPerGhsDay
		if hashprice <= 0 {
			hashprice = HashpriceFromNbits(job.Nbits)
		}
		allotment := SharesToAllotmentMs(stats.HashrateGhs(), hashprice, set.PricePerStep, set.StepMs)
		if allotment > 0 {
			// An accepted share credits access even when it is the client's
			// first request of any kind: AddAllotment creates the session.
			if err := s.creditor.AddAllotment(client, MetricMilliseconds, allotment); err != nil {
				// The share was valid; the credit failed. Answering
				// accepted:true would tell the miner it has been paid for. The
				// firmware has no such path (its session table cannot fail), so
				// this is a 500 the contract does not otherwise have — honest,
				// and documented in REPORT.md rather than hidden.
				s.releaseShare(key)
				writeLiteral(w, http.StatusInternalServerError, `{"error":"credit failed"}`)
				return
			}
		}
	}

	g := 0.0
	if stats != nil {
		g = stats.HashrateGhs()
	}

	// The claim taken above stands as the record that this share has been paid.
	// A share that was NOT credited must give it back, or a miner that fixed its
	// ntime or difficulty would be locked out of retrying it.
	if !shareValid || stats == nil {
		s.releaseShare(key)
	}

	// accepted is what the client is told; credit is what was granted. They are
	// the same here because a credit failure returns 500 above.
	writeJSON(w, http.StatusOK, shareResponse{Accepted: shareValid, HashrateGhs: g})
}

// fieldPresent returns the field's numeric value when the key exists, and nil
// when it does not. A present key whose value is not a number reads as 0, which
// is what cJSON's valuedouble answers for a string or a null.
func fieldPresent(raw map[string]json.RawMessage, key string) *uint32 {
	v, ok := raw[key]
	if !ok {
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(v, &n); err == nil {
		if f, err := n.Float64(); err == nil {
			u := uint32(f)
			return &u
		}
	}
	var zero uint32
	return &zero
}

func writeLiteral(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		writeLiteral(w, http.StatusInternalServerError, `{"error":"encode failed"}`)
		return
	}
	writeLiteral(w, status, string(body))
}

// ParseUintField is a small helper for a caller building Settings from an
// operator string (config or environment): an unparseable or empty value keeps
// the default instead of becoming zero.
func ParseUintField(s string, def uint64) uint64 {
	if v, err := strconv.ParseUint(s, 10, 64); err == nil && v > 0 {
		return v
	}
	return def
}
