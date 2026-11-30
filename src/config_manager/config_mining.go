package config_manager

// MiningConfig is the operator-side setup for selling access for hashing —
// the Go gateway's half of the ESP32 miner contract (GET /mining/job, POST
// /mining/share).
//
// It is OFF by default. Selling time for hashes is a business decision the
// operator owns, and an ESP32 pointed at a gateway that has not opted in gets
// the same 503 {"error":"no job"} it gets from an ESP32 whose own stratum
// upstream is down — a refusal, not a silent wrong answer.
//
// The whole section is declared intent in this package: the mining service
// reads it (via src/mining and main.go) but nothing in config_manager acts on
// it, exactly like discovery_publish.
type MiningConfig struct {
	// Enabled decides whether the two routes are registered at all. Off means
	// the paths 404 on this gateway, the way they do on a gateway of a version
	// that never had them.
	Enabled bool `json:"enabled"`

	// StratumURL is the pool this gateway gets jobs from, as host:port
	// ("public-pool.io:21496"). Empty with Enabled means the routes answer 503
	// {"error":"no job"} forever: there is no synthetic job, because crediting
	// a miner for hashes no pool ever asked for is a wrong answer dressed as an
	// answer.
	StratumURL string `json:"stratum_url,omitempty"`

	// StratumWorker and StratumPassword are the mining.authorize credentials
	// for StratumURL. The password is a SECRET and is redacted on every read
	// path like PrivateKey and MPTCPBonding.Password.
	StratumWorker   string `json:"stratum_worker,omitempty"`
	StratumPassword string `json:"stratum_password,omitempty"`

	// StepMs is the millisecond step a share is credited against, i.e. how much
	// access one step of the gate's price buys. Zero takes the default the
	// ESP32 firmware uses (60000).
	//
	// This is separate from the top-level StepSize because a mining credit is
	// always expressed in milliseconds even on a `metric: bytes` gate: the
	// firmware's share handler creates a millisecond session, so a gateway that
	// credited bytes would credit a unit its own meter never reads. See
	// src/mining.SharesToAllotmentMs.
	StepMs uint64 `json:"step_ms,omitempty"`

	// ShareDifficulty is the difficulty a submitted share must meet to be
	// credited (the firmware stratum proxy's s_difficulty). Zero takes the
	// firmware default of 1.
	//
	// It is a LOCAL knob, not the pool's vardiff: the pool's own difficulty
	// decides whether the pool accepts the share, and this one decides what
	// this gateway pays for. It must be set to something a real ESP32 can
	// actually reach in a few seconds, or the miner earns nothing.
	ShareDifficulty float64 `json:"share_difficulty,omitempty"`

	// HashpriceSatsPerGhsDay overrides the hashprice the gateway quotes in
	// /mining/job and credits at. Zero means "derive it from the job's nbits",
	// which is what the firmware does. An operator pinning it is asserting a
	// price; deriving it is asserting the network's.
	HashpriceSatsPerGhsDay float64 `json:"hashprice_sats_per_ghs_day,omitempty"`
}
