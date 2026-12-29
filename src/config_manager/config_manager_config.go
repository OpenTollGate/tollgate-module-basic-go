package config_manager

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"strings"
	"time"
)

const profitShareSumTolerance = 1e-6

// Config represents the main configuration for the Tollgate service.
type Config struct {
	// TransportMode is desired operator intent. It is intentionally separate
	// from the computed TransportStatus: capability probe results must never be
	// persisted as an operator choice. The default retains ordinary failover.
	TransportMode string `json:"transport_mode"`
	FIPSUnderlay  string `json:"fips_underlay"`
	FIPSScope     string `json:"fips_scope"`
	MeshUnderlay  string `json:"mesh_underlay"`
	// MultiWAN is optional declared intent; validation and policy derivation live in multi_wan.
	MultiWAN         *MultiWANConfig     `json:"multi_wan,omitempty"`
	ConfigVersion    string              `json:"config_version"`
	LogLevel         string              `json:"log_level"`
	AcceptedMints    []MintConfig        `json:"accepted_mints"`
	ProfitShare      []ProfitShareConfig `json:"profit_share"`
	StepSize         uint64              `json:"step_size"`
	Margin           float64             `json:"margin,omitempty"`
	Metric           string              `json:"metric"`
	ShowSetup        bool                `json:"show_setup"`
	ResellerMode     bool                `json:"reseller_mode"`
	RedirectURL      string              `json:"redirect_url,omitempty"`
	AuthDelaySeconds int                 `json:"auth_delay_seconds,omitempty"`
	// Wallet selects the Cashu backend the merchant service runs on
	// (#1139): "" or "default" = the in-process gonuts wallet (identical
	// to the pre-selection behavior for legacy configs without the
	// section), "cdk" = the cdk-walletd sidecar daemon over AF_UNIX at
	// Socket. The selection seam is tollwallet.OpenWallet; the merchant
	// service routes every wallet construction through it.
	Wallet WalletBackendConfig `json:"wallet,omitempty"`
	// Update selects which release channel this router follows (operator
	// decision 2026-12-09: both stable and alpha exist, the operator switches
	// between them in settings). This is one config axis with two values, not
	// "track both at once": the configured channel is the one the checker
	// compares against and the other is never fetched.
	//
	// It lives HERE, on the main Config, rather than on InstallConfig.
	// InstallConfig.ReleaseChannel is dead: InstallConfig is absent from
	// GetConfigSchema and is not covered by TestSchemaCoversAllConfigStruct
	// Fields, so a value stored there would never render in the admin board.
	// Removing that dead field is a separate change.
	Update                 UpdateConfig                 `json:"update"`
	UpstreamDetector       UpstreamDetectorConfig       `json:"upstream_detector"`
	UpstreamSessionManager UpstreamSessionManagerConfig `json:"upstream_session_manager"`
	UpstreamWifi           UpstreamWifiConfig           `json:"upstream_wifi"`
	// MaintainerNpub names the Nostr identity that owns this tollgate. It is
	// the authorization boundary of the CVM control plane: only this npub may
	// call a state-changing tool over Nostr (see
	// docs/architecture/cvm-control-plane-decision.md, D3). It is ALSO the
	// discovery key — the router publishes it in the `p` tag of its kind-11316
	// announcement, which is how a dashboard finds every tollgate one
	// maintainer owns without any registry (D4).
	//
	// Empty is the "unclaimed" sentinel and is legal: a router that has not
	// been claimed still serves customers, it just cannot be managed remotely
	// and does not appear in anyone's fleet view. Anything non-empty must be a
	// bech32 npub1… key — see ValidateMaintainerNpub for why a raw hex pubkey
	// is refused rather than normalized.
	MaintainerNpub string `json:"maintainer_npub,omitempty"`
	// MPTCPBonding is an OPTIONAL multi-WAN bond. It is off by default and
	// nothing in this package acts on it: the mptcp_bonding module reads it and
	// renders the kernel state. Declared here so the schema entry is not an
	// orphan (TestSchemaHasNoOrphanEntries), and so an operator can set it
	// through the normal `tollgate config` path.
	//
	// The Password field is a SECRET and must be redacted on every read path,
	// like PrivateKey above.
	MPTCPBonding MPTCPBondingConfig `json:"mptcp_bonding,omitempty"`
	// Mining is an OPTIONAL, opt-in proof-of-work tariff / ehash settlement
	// layer. Disabled by default: with mining.enabled=false the router behaves
	// exactly like a plain TollGate. The mining package reads this section;
	// this package only declares the schema-backed contract so operators can
	// set it through the normal `tollgate config` / admin UI path.
	//
	// PoolPassword is a SECRET and must be redacted on every read path.
	Mining MiningConfig `json:"mining,omitempty"`
	// Radius is an OPTIONAL, opt-in RADIUS responder (Cashu ecash as the
	// RADIUS credential). Disabled by default and independent of the base
	// TollGate path: radius.enabled=false changes nothing and opens no port.
	// The radiusserver package reads this section; this package only
	// declares the schema-backed contract so operators can set it through
	// the normal `tollgate config` / admin UI path.
	Radius RadiusConfig `json:"radius,omitempty"`
	// Operator-settable network settings. Declared intent: nothing reads these
	// fields directly. The applier in src/cli/operator_settings.go converges
	// them onto the router (UCI wireless + the admin-access nft fragment) on
	// every config set/save, on `tollgate config apply`, and at daemon start.
	// See docs/architecture/lan-port-management-bridge-decision.md (D9-D12).
	//
	// PrivateSSID/PrivateKey are empty by default, which means "keep whatever
	// the router already has" (99-tollgate-setup mints the first values): an
	// empty field is never written over a value the operator or the minter put
	// on the box, so an upgrade cannot revert a router's private network.
	// PrivateKey is a SECRET: it is redacted on every read path (see
	// cli.redactSecretFields) and a wholesale save that omits or blanks it
	// preserves the stored value rather than clearing it.
	PrivateSSID         string `json:"private_ssid,omitempty"`
	SSIDSuffix          string `json:"ssid_suffix,omitempty"`
	PrivateSSIDOperator string `json:"private_ssid_operator,omitempty"`
	PrivateKey          string `json:"private_key,omitempty"`
	PrivateEncryption   string `json:"private_encryption"`
	AdminAccess         string `json:"admin_access"`
	// PaidBridge names the bridge device that carries paid/captive clients
	// (`br-lan` on the stock layout, `br-tollgate` on an isolated one).
	//
	// This is published intent, not a router mutation: management clients
	// (Archy, dashboards) and the feed's NDS fragment read it instead of
	// hardcoding a bridge name. Empty means "derive it from the paid AP's
	// network at install time". It is a device name, not a UCI network name.
	PaidBridge string `json:"paid_bridge,omitempty"`
	// EntryUI decides which UI owns the router's entry port pair (:8080 + :443).
	// It is declared intent, like the four fields above: nothing reads the value
	// directly. The uci-defaults writers (the module's 99 and the portal's 92)
	// read it from config.json and bind the two uhttpd sections accordingly,
	// behind the D4 marker gate — a router carrying only one half of the pair
	// keeps the legacy mapping rather than fighting over a port. See
	// docs/architecture/default-ui-and-entry-port-decision.md (D1-D4).
	EntryUI string `json:"entry_ui"`
	// ClosingMintMigration controls the guarded migration of funds held at a
	// mint classified as closing/sunset. Defaults are safe: no automatic melt
	// unless AutoMigrate is explicitly enabled, and destination falls back to
	// the owner identity's lightning_address in identities.json.
	ClosingMintMigration ClosingMintMigrationConfig `json:"closing_mint_migration,omitempty"`
	// Publishing controls optional coarse fleet telemetry. It is disabled by
	// default and never carries location, credentials, user traffic, or
	// per-router topology.
	Publishing PublishingConfig `json:"publishing,omitempty"`
}

// PublishingConfig is optional coarse aggregate publication intent.
type PublishingConfig struct {
	Enabled         bool   `json:"enabled"`
	Endpoint        string `json:"endpoint"`
	IntervalSeconds int    `json:"interval_seconds"`
}

// ClosingMintMigrationConfig configures guarded closing-mint fund migration.
type ClosingMintMigrationConfig struct {
	AutoMigrate            bool   `json:"auto_migrate,omitempty"`
	DryRun                 bool   `json:"dry_run,omitempty"`
	MaxFeeSats             uint64 `json:"max_fee_sats,omitempty"`
	PayoutLightningAddress string `json:"payout_lightning_address,omitempty"`
}

type UpstreamWifiConfig struct {
	ScanIntervalSeconds    int  `json:"scan_interval_seconds"`
	FastCheckSeconds       int  `json:"fast_check_seconds"`
	LostThreshold          int  `json:"lost_threshold"`
	HysteresisDB           int  `json:"hysteresis_db"`
	SignalFloor            int  `json:"signal_floor"`
	BlacklistTTLMinutes    int  `json:"blacklist_ttl_minutes"`
	EmergencyPenalty       int  `json:"emergency_penalty"`
	MaxConsecutiveFailures int  `json:"max_consecutive_failures"`
	SwitchCooldownMinutes  int  `json:"switch_cooldown_minutes"`
	StartupGraceSeconds    int  `json:"startup_grace_seconds"`
	PostSwitchWaitSeconds  int  `json:"post_switch_wait_seconds"`
	DHCPTimeoutSeconds     int  `json:"dhcp_timeout_seconds"`
	ManualPauseSeconds     int  `json:"manual_pause_seconds"`
	VendorIEDiscovery      bool `json:"vendor_ie_discovery"`
}

// MPTCPBondingConfig describes an optional MPTCP multi-WAN bond.
//
// Every field is optional and the whole section is absent on a node that has
// not opted in: LoadConfig in the mptcp_bonding module treats an absent section
// as a disabled bond rather than an error, so an upgrade never fails on it.
//
// Password is a SECRET and must be redacted on read paths.
type MPTCPBondingConfig struct {
	Enabled  bool                `json:"enabled"`
	Policy   string              `json:"policy,omitempty"`
	Server   string              `json:"server,omitempty"`
	Method   string              `json:"method,omitempty"`
	Password string              `json:"password,omitempty"`
	Uplinks  []MPTCPUplinkConfig `json:"uplinks,omitempty"`
	// Transport controls the MPTCP far-end shape. Empty retains the legacy
	// advertised-address form; proxy-terminated is the explicit NAT-safe form.
	Transport    string `json:"transport,omitempty"`
	Subflows     int    `json:"subflows,omitempty"`
	SteeringCIDR string `json:"steering_cidr,omitempty"`
	SocksPort    int    `json:"socks_port,omitempty"`
	TproxyPort   int    `json:"tproxy_port,omitempty"`
	FwMark       string `json:"fwmark,omitempty"`
	FwMarkTable  int    `json:"fwmark_table,omitempty"`
}

// MPTCPUplinkConfig is one member of the bond. Address may be empty, in which
// case it is learned at runtime when the interface acquires a lease.
type MPTCPUplinkConfig struct {
	Interface string `json:"interface"`
	Address   string `json:"address,omitempty"`
}

// MiningConfig is the opt-in mining / proof-of-work tariff and ehash
// settlement block. It is disabled by default and independent of the rest of
// the configuration: an absent section (or enabled=false) changes nothing.
//
// Backend selection mirrors wallet.backend: "stratum_v1" is the pure-Go
// transparent Stratum V1 proxy with local share accounting (no mint, no
// bearer token); "stratum_v2" delegates to an external SV2/ehash translator +
// CDK wallet sidecar (the Go binary never links Rust or Noise).
type MiningConfig struct {
	Enabled bool   `json:"enabled"`
	Backend string `json:"backend"`
	// PoolMode labels the upstream payout model selected by the operator. It
	// never selects a provider, endpoint, payout address, or credential: those
	// remain explicit site-local settings. Valid modes are custom, shared,
	// pplns, and solo.
	PoolMode     string                `json:"pool_mode"`
	ListenPort   int                   `json:"listen_port"`
	UpstreamPool string                `json:"upstream_pool"`
	PoolWorker   string                `json:"pool_worker"`
	PoolPassword string                `json:"pool_password"`
	StratumV1    MiningStratumV1Config `json:"stratum_v1"`
	StratumV2    MiningStratumV2Config `json:"stratum_v2"`
}

// MiningStratumV1Config configures the pure-Go Stratum V1 proxy and its
// local-session credit tariff.
type MiningStratumV1Config struct {
	// CreditBytesPerDifficulty is the number of bytes granted per unit of
	// accepted share difficulty (0 disables byte credit).
	CreditBytesPerDifficulty uint64 `json:"credit_bytes_per_difficulty"`
	// CreditMillisPerDifficulty is the number of milliseconds granted per
	// unit of accepted share difficulty (0 disables time credit).
	CreditMillisPerDifficulty uint64 `json:"credit_millis_per_difficulty"`
	// MinShareDifficulty is the minimum pool difficulty a share must carry
	// before it earns any credit (default 1.0).
	MinShareDifficulty float64 `json:"min_share_difficulty"`
	// MaxSessionCreditBytes / MaxSessionCreditMillis cap total credit per
	// client MAC (0 means no local cap; operators should set one).
	MaxSessionCreditBytes  uint64 `json:"max_session_credit_bytes"`
	MaxSessionCreditMillis uint64 `json:"max_session_credit_millis"`
	// AllowPreauthStratum adds the narrow NDS pre-auth allow-list entry for
	// the proxy listener port so unpaid clients can submit shares to earn a
	// throttled session. No other pre-auth traffic is opened.
	AllowPreauthStratum bool `json:"allow_preauth_stratum"`
	// ValidateShares enables local header-hash validation against the tracked
	// job/difficulty before a pool-accepted submit is credited (default true).
	ValidateShares bool `json:"validate_shares"`
}

// MiningStratumV2Config configures the external SV2 / ehash / CDK sidecar
// bridge. No private keys or mint secrets belong here; they stay in the
// trust root / OpenBao and are injected into the sidecar at deploy time.
type MiningStratumV2Config struct {
	EhashMintURL    string `json:"ehash_mint_url"`
	MintKeysetID    string `json:"mint_keyset_id"`
	Unit            string `json:"unit"`
	PoolNoisePubkey string `json:"pool_noise_pubkey"`
	CDKSocket       string `json:"cdk_socket"`
	SidecarSocket   string `json:"sidecar_socket"`
	// Settlement limits are mandatory when the SV2/eHash backend is enabled.
	// The external sidecar must enforce them before creating an outgoing
	// settlement; the Go process includes them in the authenticated local
	// contract but never handles wallet credentials.
	MaxSettlementSats      uint64 `json:"max_settlement_sats"`
	MaxDailySettlementSats uint64 `json:"max_daily_settlement_sats"`
	MaxFeeSats             uint64 `json:"max_fee_sats"`
	StopOnUnknown          bool   `json:"stop_on_unknown"`
}

// DefaultMiningConfig returns the opt-in mining defaults (disabled). It is
// shared by NewDefaultConfig and by the mining runtime so configs created
// before this section existed get the same safe defaults.
func DefaultMiningConfig() MiningConfig {
	return MiningConfig{
		Enabled:      false,
		Backend:      "stratum_v1",
		PoolMode:     "custom",
		ListenPort:   3333,
		UpstreamPool: "",
		PoolWorker:   "",
		PoolPassword: "",
		StratumV1: MiningStratumV1Config{
			CreditBytesPerDifficulty:  0,
			CreditMillisPerDifficulty: 0,
			MinShareDifficulty:        1.0,
			MaxSessionCreditBytes:     0,
			MaxSessionCreditMillis:    0,
			AllowPreauthStratum:       false,
			ValidateShares:            true,
		},
		StratumV2: MiningStratumV2Config{
			EhashMintURL:    "",
			MintKeysetID:    "",
			Unit:            "ehash",
			PoolNoisePubkey: "",
			CDKSocket:       "/var/run/cdk-walletd.sock",
			SidecarSocket:   "/var/run/tollgate-sv2-sidecar.sock",
		},
	}
}

// ApplyDefaults fills zero-valued mining fields with their declared defaults
// without turning mining on. Safe to call on legacy configs that predate the
// section.
func (m *MiningConfig) ApplyDefaults() {
	d := DefaultMiningConfig()
	// A legacy config with no mining section (or one where only enabled was
	// set via `tollgate config set mining.enabled true`) has Backend==""; in
	// that case adopt the full safe defaults, including ValidateShares=true.
	// Once Backend is present (saved through the schema/UI), an explicit
	// validate_shares=false is preserved.
	if m.Backend == "" {
		m.Backend = d.Backend
		m.StratumV1.ValidateShares = d.StratumV1.ValidateShares
	}
	if m.PoolMode == "" {
		m.PoolMode = d.PoolMode
	}
	if m.ListenPort == 0 {
		m.ListenPort = d.ListenPort
	}
	if m.StratumV1.MinShareDifficulty == 0 {
		m.StratumV1.MinShareDifficulty = d.StratumV1.MinShareDifficulty
	}
	if m.StratumV2.Unit == "" {
		m.StratumV2.Unit = d.StratumV2.Unit
	}
	if m.StratumV2.CDKSocket == "" {
		m.StratumV2.CDKSocket = d.StratumV2.CDKSocket
	}
	if m.StratumV2.SidecarSocket == "" {
		m.StratumV2.SidecarSocket = d.StratumV2.SidecarSocket
	}
}

// RadiusConfig is the opt-in RADIUS responder block. It is disabled by
// default and independent of the rest of the configuration: an absent
// section (or enabled=false) changes nothing and opens no port.
//
// The listener binds to loopback by default (Mode A: hostapd on the same
// router). A LAN or headend address is an explicit operator decision. The
// shared secrets never live in this file: SecretsFile points at a 0600,
// root-readable file the responder parses at start.
type RadiusConfig struct {
	Enabled bool `json:"enabled"`
	// Listen is the UDP listen address. Default 127.0.0.1:1812 keeps the
	// responder off every external interface until an operator says
	// otherwise (decision D5: enabling RADIUS must not widen exposure by
	// surprise).
	Listen string `json:"listen"`
	// SecretsFile is the path to the per-NAS shared-secret file. Empty
	// means the responder refuses every request (no secrets, no service).
	SecretsFile string `json:"secrets_file"`
	// Mode selects the authentication mode. "pap" is the only supported
	// mode; RadSec is a later, feature-flagged addition and is not
	// selectable here (an enum of one cannot be widened by a typo).
	Mode string `json:"mode"`
	// SessionUnit selects which amount the Access-Accept Session-Timeout is
	// derived from. "time" is the only supported unit; byte-metered
	// sessions are a later addition handled through accounting phases.
	SessionUnit string `json:"session_unit"`
}

// DefaultRadiusConfig returns the opt-in RADIUS defaults (disabled,
// loopback-only). It is shared by NewDefaultConfig and so configs created
// before this section existed get the same safe defaults.
func DefaultRadiusConfig() RadiusConfig {
	return RadiusConfig{
		Enabled:     false,
		Listen:      "127.0.0.1:1812",
		SecretsFile: "",
		Mode:        "pap",
		SessionUnit: "time",
	}
}

// ApplyDefaults fills zero-valued radius fields with their declared defaults
// without turning the responder on. Safe to call on legacy configs that
// predate the section.
func (r *RadiusConfig) ApplyDefaults() {
	d := DefaultRadiusConfig()
	if r.Listen == "" {
		r.Listen = d.Listen
	}
	if r.Mode == "" {
		r.Mode = d.Mode
	}
	if r.SessionUnit == "" {
		r.SessionUnit = d.SessionUnit
	}
}

// MintConfig holds configuration for a specific mint.
type MintConfig struct {
	URL                     string `json:"url"`
	MinBalance              uint64 `json:"min_balance"`
	BalanceTolerancePercent uint64 `json:"balance_tolerance_percent"`
	PayoutIntervalSeconds   uint64 `json:"payout_interval_seconds"`
	MinPayoutAmount         uint64 `json:"min_payout_amount"`
	PricePerStep            uint64 `json:"price_per_step"`
	PriceUnit               string `json:"price_unit"`
	// Unit names the ecash unit this mint issues and this config prices, as
	// the mint declares it on the wire ("sat", "msat", "usd", or an
	// operator-issued custom unit such as "mb"/"min"). Empty means "sat":
	// every pre-existing config is a satoshi mint, and the merchant prices
	// sat tokens against it without a config change. A token in any OTHER
	// unit is refused rather than mispriced — the 2026-10 draft integration
	// with an operator-run CDK mint depends on this being explicit.
	Unit             string `json:"unit"`
	MinPurchaseSteps uint64 `json:"purchase_min_steps"`
}

// UnmarshalJSON accepts both "purchase_min_steps" (the Go field tag) and
// "min_purchase_steps" (the key shipped in early FreedomTechFeed package
// configs) for backward compatibility, and defaults MinPurchaseSteps to 1
// when absent or zero — a purchase of fewer than one step is meaningless
// and clients (cashud, wally) reject advertisements with min_steps=0.
func (m *MintConfig) UnmarshalJSON(data []byte) error {
	type MintConfigAlias MintConfig
	var alias MintConfigAlias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*m = MintConfig(alias)
	if m.MinPurchaseSteps == 0 {
		// Probed through a raw map, not a tagged struct: the schema contract
		// (js-schema-lint) counts every struct json tag in this package as a
		// config surface, and the legacy key is an input spelling, not one.
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err == nil {
			if legacy, ok := raw["min_purchase_steps"]; ok {
				var legacySteps uint64
				if err := json.Unmarshal(legacy, &legacySteps); err == nil && legacySteps > 0 {
					m.MinPurchaseSteps = legacySteps
				}
			}
		}
	}
	if m.MinPurchaseSteps == 0 {
		m.MinPurchaseSteps = 1
	}
	return nil
}

// ProfitShareConfig defines how profits are shared.
type ProfitShareConfig struct {
	Factor   float64 `json:"factor"`
	Identity string  `json:"identity"`
}

// WalletBackendConfig selects the merchant service's Cashu wallet backend.
// An empty Backend (an absent section in legacy configs) selects the default
// in-process wallet — the selection itself happens in tollwallet.OpenWallet,
// the one seam every wallet construction must pass through (#1139, #1157).
type WalletBackendConfig struct {
	// Backend: "default" (in-process gonuts wallet) or "cdk" (the
	// cdk-walletd sidecar daemon over AF_UNIX).
	Backend string `json:"backend,omitempty"`
	// Socket is the sidecar's AF_UNIX socket path (backend=cdk only).
	Socket string `json:"socket,omitempty"`
}

// UpdateConfig holds the release-channel selection.
type UpdateConfig struct {
	// Channel is the release channel this router follows: "stable" or
	// "alpha". An empty value means stable, so a config written before the
	// field existed keeps working without a migration write.
	Channel string `json:"channel,omitempty"`
}

// UpdateChannel returns the configured release channel with the empty value
// resolved to stable. An unrecognised value is returned as-is so the checker
// reports it rather than silently following a channel nobody selected.
func (c *Config) UpdateChannel() string {
	if c == nil {
		return "stable"
	}
	ch := strings.ToLower(strings.TrimSpace(c.Update.Channel))
	if ch == "" {
		return "stable"
	}
	return ch
}

// UpstreamDetectorConfig holds configuration for the upstream_detector module
type UpstreamDetectorConfig struct {
	// Probing settings
	ProbeTimeout    time.Duration `json:"probe_timeout"`
	ProbeRetryCount int           `json:"probe_retry_count"`
	ProbeRetryDelay time.Duration `json:"probe_retry_delay"`

	// Validation settings
	RequireValidSignature bool `json:"require_valid_signature"`

	// Interface filtering
	IgnoreInterfaces []string `json:"ignore_interfaces"`
	OnlyInterfaces   []string `json:"only_interfaces"`

	// Discovery deduplication
	DiscoveryTimeout time.Duration `json:"discovery_timeout"`
}

// UpstreamSessionManagerConfig holds configuration for the upstream_session_manager module
type UpstreamSessionManagerConfig struct {
	// Simple budget settings
	MaxPricePerMillisecond float64 `json:"max_price_per_millisecond"` // Max sats per ms (can be fractional)
	MaxPricePerByte        float64 `json:"max_price_per_byte"`        // Max sats per byte (can be fractional)

	// Trust settings
	Trust TrustConfig `json:"trust"`

	// Session settings
	Sessions SessionConfig `json:"sessions"`

	// Usage tracking settings
	UsageTracking UsageTrackingConfig `json:"usage_tracking"`
}

// TrustConfig holds trust policy configuration
type TrustConfig struct {
	DefaultPolicy string   `json:"default_policy"` // "trust_all", "trust_none"
	Allowlist     []string `json:"allowlist"`      // Trusted pubkeys
	Blocklist     []string `json:"blocklist"`      // Blocked pubkeys
}

// SessionConfig holds session management configuration
type SessionConfig struct {
	PreferredSessionIncrementsMilliseconds uint64 `json:"preferred_session_increments_milliseconds"` // Preferred increment for time sessions
	PreferredSessionIncrementsBytes        uint64 `json:"preferred_session_increments_bytes"`        // Preferred increment for data sessions
	MillisecondRenewalOffset               uint64 `json:"millisecond_renewal_offset"`                // Milliseconds before expiry to trigger renewal (e.g., 5000 = 5 seconds)
	BytesRenewalOffset                     uint64 `json:"bytes_renewal_offset"`                      // Bytes before limit to trigger renewal (e.g., 5242880 = 5 MB)
}

// UsageTrackingConfig holds usage tracking configuration
type UsageTrackingConfig struct {
	DataMonitoringInterval time.Duration `json:"data_monitoring_interval"`
}

func (c *Config) ValidateProfitShare() error {
	if len(c.ProfitShare) == 0 {
		return fmt.Errorf("profit_share is empty: at least one entry required")
	}
	var sum float64
	for i, ps := range c.ProfitShare {
		if ps.Factor < 0 {
			return fmt.Errorf("profit_share[%d] (%q) has negative factor %v", i, ps.Identity, ps.Factor)
		}
		if ps.Factor > 1.0 {
			return fmt.Errorf("profit_share[%d] (%q) has factor %v > 1.0 (use decimal ratio, not percentage)", i, ps.Identity, ps.Factor)
		}
		sum += ps.Factor
	}
	if math.Abs(sum-1.0) > profitShareSumTolerance {
		return fmt.Errorf("profit_share factors must sum to 1.0, got %v (%.1f%% will remain in wallet each payout cycle)", sum, (1.0-sum)*100)
	}
	return nil
}

// LoadConfig loads and parses config.json.
func LoadConfig(filePath string) (*Config, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // Return nil config if file does not exist
		}
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil // Return nil config if file is empty
	}
	var config Config
	err = json.Unmarshal(data, &config)
	if err != nil {
		return nil, err
	}
	// A mint that publishes a unit it does not issue must stop the router here,
	// on every load — not only on first boot. The customer would pay in a unit
	// the gate then refuses: value leaves and no access arrives. No pre-existing
	// config can trip this (both unit fields empty mean sat; a mismatch needs an
	// explicitly configured custom unit), so refusing cannot break a working
	// router.
	if err := config.ValidateAdvertisedUnitsForConfig(); err != nil {
		return nil, fmt.Errorf("config %s advertises a unit it does not issue: %w", filePath, err)
	}
	return &config, nil
}

// SaveConfig saves config.json.
// SaveConfig persists the config atomically (writeFileDurably: temp +
// fsync + rename, with an in-place fallback for pinned inodes): a plain
// os.WriteFile killed mid-write (power loss, procd respawn in the write
// window — the #402 incident class) leaves a truncated file, which the
// loader then routes into the backup-and-defaults path: the operator's
// accepted mints silently become the factory set.
func SaveConfig(filePath string, config *Config) error {
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileDurably(filePath, data); err != nil {
		return fmt.Errorf("persist config: %w", err)
	}
	return nil
}

func defaultProductionMints() []MintConfig {
	return []MintConfig{
		{
			URL:                     "https://mint.minibits.cash/Bitcoin",
			MinBalance:              64,
			BalanceTolerancePercent: 10,
			PayoutIntervalSeconds:   60,
			MinPayoutAmount:         128,
			PricePerStep:            1,
			PriceUnit:               "sat",
			MinPurchaseSteps:        1,
		},
		{
			URL:                     "https://mint.lnserver.com",
			MinBalance:              64,
			BalanceTolerancePercent: 10,
			PayoutIntervalSeconds:   60,
			MinPayoutAmount:         128,
			PricePerStep:            1,
			PriceUnit:               "sat",
			MinPurchaseSteps:        1,
		},
		{
			URL:                     "https://mint.macadamia.cash",
			MinBalance:              64,
			BalanceTolerancePercent: 10,
			PayoutIntervalSeconds:   60,
			MinPayoutAmount:         128,
			PricePerStep:            1,
			PriceUnit:               "sat",
			MinPurchaseSteps:        1,
		},
		{
			URL:                     "https://mint.westernbtc.com",
			MinBalance:              64,
			BalanceTolerancePercent: 10,
			PayoutIntervalSeconds:   60,
			MinPayoutAmount:         128,
			PricePerStep:            1,
			PriceUnit:               "sat",
			MinPurchaseSteps:        1,
		},
		{
			URL:                     "https://kashu.me",
			MinBalance:              64,
			BalanceTolerancePercent: 10,
			PayoutIntervalSeconds:   60,
			MinPayoutAmount:         128,
			PricePerStep:            1,
			PriceUnit:               "sat",
			MinPurchaseSteps:        1,
		},
		{
			URL:                     "https://mint.cubabitcoin.org",
			MinBalance:              64,
			BalanceTolerancePercent: 10,
			PayoutIntervalSeconds:   60,
			MinPayoutAmount:         128,
			PricePerStep:            1,
			PriceUnit:               "sat",
			MinPurchaseSteps:        1,
		},
	}
}

func defaultTestMint() MintConfig {
	return MintConfig{
		URL:                     "https://testnut.cashu.exchange",
		MinBalance:              0,
		BalanceTolerancePercent: 0,
		PayoutIntervalSeconds:   999999,
		MinPayoutAmount:         999999,
		PricePerStep:            1,
		PriceUnit:               "sat",
		MinPurchaseSteps:        1,
	}
}

// IsDevBuild returns true when the binary was built from a non-main branch.
func IsDevBuild() bool {
	if GitBranch == "main" || GitBranch == "unknown" || GitBranch == "" {
		return false
	}
	return true
}

// NewDefaultConfig creates a Config with default values.
func NewDefaultConfig() *Config {
	mints := defaultProductionMints()
	if IsDevBuild() {
		testMint := defaultTestMint()
		log.Printf("WARN: dev build detected (branch=%s), injecting test mint: %s", GitBranch, testMint.URL)
		mints = append(mints, testMint)
	}

	return &Config{
		ConfigVersion: "v0.0.11",
		TransportMode: TransportModeFailover,
		FIPSUnderlay:  FIPSUnderlayDirect,
		FIPSScope:     FIPSScopeDisabled,
		MeshUnderlay:  MeshUnderlayNone,
		LogLevel:      "info",
		AcceptedMints: mints,
		ProfitShare: []ProfitShareConfig{
			{
				Factor:   0.79,
				Identity: "owner",
			},
			{
				Factor:   0.07,
				Identity: "c08r4d0r",
			},
			{
				Factor:   0.07,
				Identity: "amperstrand",
			},
			{
				Factor:   0.07,
				Identity: "origami74",
			},
		},
		Wallet: WalletBackendConfig{
			Backend: "default",
			Socket:  "/var/run/cdk-walletd.sock",
		},
		Update: UpdateConfig{
			Channel: "stable",
		},
		StepSize:     22020096, // 21 MiB
		Margin:       0.1,
		Metric:       "bytes",
		ShowSetup:    true,
		ResellerMode: true,
		UpstreamDetector: UpstreamDetectorConfig{
			ProbeTimeout:          10 * time.Second,
			ProbeRetryCount:       3,
			ProbeRetryDelay:       2 * time.Second,
			RequireValidSignature: true,
			IgnoreInterfaces:      []string{"lo", "docker0", "br-lan", "hostap0"},
			OnlyInterfaces:        []string{},
			DiscoveryTimeout:      300 * time.Second,
		},
		UpstreamSessionManager: UpstreamSessionManagerConfig{
			MaxPricePerMillisecond: 0.002777777778,   // 10k sats/hr
			MaxPricePerByte:        0.00003725782414, // 5k sats/gbit
			Trust: TrustConfig{
				DefaultPolicy: "trust_all",
				Allowlist:     []string{},
				Blocklist:     []string{},
			},
			Sessions: SessionConfig{
				PreferredSessionIncrementsMilliseconds: 60000,      // 1 minute
				PreferredSessionIncrementsBytes:        2500000000, // ~2.5 GB prepay per renewal
				MillisecondRenewalOffset:               10000,      // 10 seconds before expiry
				BytesRenewalOffset:                     1225000000, // 49% of the preferred bytes increment
			},
			UsageTracking: UsageTrackingConfig{
				DataMonitoringInterval: 500 * time.Millisecond,
			},
		},
		UpstreamWifi: UpstreamWifiConfig{
			ScanIntervalSeconds:    300,
			FastCheckSeconds:       30,
			LostThreshold:          2,
			HysteresisDB:           12,
			SignalFloor:            -85,
			BlacklistTTLMinutes:    60,
			EmergencyPenalty:       20,
			MaxConsecutiveFailures: 3,
			SwitchCooldownMinutes:  10,
			StartupGraceSeconds:    90,
			PostSwitchWaitSeconds:  5,
			DHCPTimeoutSeconds:     180,
			ManualPauseSeconds:     120,
			VendorIEDiscovery:      false,
		},
		// Empty means "keep what the router already has" — see the field
		// comments on Config. These two are the literals the schema declares,
		// so defaults_parity_test.go pins them together.
		PrivateSSID:         "",
		SSIDSuffix:          "",
		PrivateSSIDOperator: "",
		PrivateKey:          "",
		PrivateEncryption:   "psk2+ccmp",
		AdminAccess:         "both",
		EntryUI:             "board",
		// MPTCP bonding is OPT-IN: Enabled is false, and the remaining fields
		// carry the schema's declared defaults so defaults_parity_test.go
		// keeps schema and code in step. An operator who never touches this
		// section gets a disabled bond and no behaviour change.
		MPTCPBonding: MPTCPBondingConfig{
			Enabled:     false,
			Policy:      "guest_only",
			Method:      "chacha20-ietf-poly1305",
			Transport:   "advertised-address",
			Subflows:    8,
			SocksPort:   1081,
			TproxyPort:  1082,
			FwMark:      "0x1",
			FwMarkTable: 100,
		},
		// Mining is OPT-IN: disabled by default, with the schema-declared
		// defaults populated so defaults_parity_test.go stays in lockstep.
		Mining: DefaultMiningConfig(),
		// Radius is OPT-IN: disabled by default, loopback-only when enabled,
		// with the schema-declared defaults populated so
		// defaults_parity_test.go stays in lockstep.
		Radius: DefaultRadiusConfig(),
		// Publishing is OPT-IN and disabled by default; no endpoint is set.
		Publishing: PublishingConfig{
			Enabled:         false,
			Endpoint:        "",
			IntervalSeconds: 300,
		},
	}
}

// entryUIMarkerPath mirrors 99-tollgate-setup's ENTRY_UI_MARKER (D4 of
// docs/architecture/default-ui-and-entry-port-decision.md): the file whose
// presence and content announce that the mode-aware portal writer
// (92-tollgate-admin-setup, shipped by the captive-portal feed) has applied
// the board mapping. A package-level var — the same seam as
// src/cmd/tollgate-cli/ui.go's entryUIMarkerPath — so tests can point it at
// a fixture instead of a live router. The Go/shell copies are fenced by
// tests/contract/check-entry-ui-marker-path.sh.
var entryUIMarkerPath = "/etc/tollgate/entry-ui-mapping"

// entryUIMarkerAnnouncesBoard reports whether this deployment can actually
// back entry_ui=board: the mode-aware portal writer must have announced the
// board mapping. An absent, unreadable, or non-board marker means it cannot —
// the same fail-closed comparison 99-tollgate-setup's ensure_entry_ui and
// tollgate-cli's entryUIMode apply.
func entryUIMarkerAnnouncesBoard() bool {
	data, err := os.ReadFile(entryUIMarkerPath)
	return err == nil && strings.TrimSpace(string(data)) == "board"
}

// applyBackedEntryUIDefault rewrites the entry_ui DEFAULT in cfg to the value
// this deployment can actually back (#928): the declared default (board) only
// when the D4 marker announces the board mapping, and the legacy luci mapping
// otherwise. An ipk-only install carries no captive-portal feed, so its
// 99-tollgate-setup has already converged the legacy port table and no board
// UI exists at all — recording board there would disagree with the converged
// listeners by construction, exactly the divergence PRTA's
// test_entry_ui_port_mapping_contract flags. Populating the backed value makes
// config.json and the port table agree from the first boot.
//
// Called ONLY on paths that write an entry_ui the operator never chose — the
// fresh-install write, the invalid-JSON rewrite, and the migration's
// empty-field population. An operator-declared value is never rewritten: D4
// leaves it recorded for the release that carries both halves.
func applyBackedEntryUIDefault(cfg *Config) {
	if cfg == nil || cfg.EntryUI != "board" || entryUIMarkerAnnouncesBoard() {
		return
	}
	log.Printf("WARNING: the entry_ui default (board) is not backed on this deployment — the admin-UI mapping marker %s is absent, so the captive-portal feed's mode-aware writer (92-tollgate-admin-setup) has not run (ipk-only install or pre-switch feed) and no board UI exists to answer the entry pair. Populating entry_ui=luci instead so config.json agrees with the legacy port table 99-tollgate-setup converged (#928). Re-vendor the feed (FreedomTechFeed/packages) so both halves ship together.", entryUIMarkerPath)
	cfg.EntryUI = "luci"
}

// EnsureDefaultConfig ensures a default config.json exists, loading from file if present.
func EnsureDefaultConfig(filePath string) (*Config, error) {
	defaultConfig := NewDefaultConfig()
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			// The #402 forensics flagged this as the one default-write path
			// with zero forensics: a config that vanishes between the read
			// and here silently reverts the router to factory mints. Say it
			// loudly so an operator reading the log can restore a backup.
			log.Printf("WARNING: %s does not exist — writing factory defaults; if this router was configured, restore from config_backups and investigate what removed the file", filePath)
			applyBackedEntryUIDefault(defaultConfig)
			return defaultConfig, SaveConfig(filePath, defaultConfig)
		}
		return nil, err // Other read error
	}

	// File exists, attempt to unmarshal
	var config Config
	unmarshalErr := json.Unmarshal(data, &config)
	profitShareErr := error(nil)
	if unmarshalErr == nil {
		profitShareErr = config.ValidateProfitShare()
	}
	if unmarshalErr != nil {
		// #929: valid JSON with a wrong shape (e.g. accepted_mints as a
		// plain string array) is an operator edit, not corruption.
		// Replacing the file with factory mints would silently swap the
		// money path on a commissioned router. Refuse to start; only
		// genuinely corrupt files (truncation, #402 class) take the
		// backup-and-defaults recovery below.
		if json.Valid(data) {
			return nil, fmt.Errorf("config %s is valid JSON but does not match the schema (%v); refusing to fall back to factory defaults — fix the field and restart", filePath, unmarshalErr)
		}
		log.Printf("WARNING: Invalid config JSON, backing up and recreating: %v", unmarshalErr)
		if backupErr := backupAndLog(filePath, configBackupDir, "config", defaultConfig.ConfigVersion); backupErr != nil {
			log.Printf("CRITICAL: Failed to backup invalid config: %v", backupErr)
			return nil, backupErr
		}
		applyBackedEntryUIDefault(defaultConfig)
		return defaultConfig, SaveConfig(filePath, defaultConfig)
	}
	if profitShareErr != nil {
		log.Printf("WARNING: Invalid profit_share, resetting to defaults: %v", profitShareErr)
		config.ProfitShare = defaultConfig.ProfitShare
	}
	// A custom-unit mint priced with a step_size from another unit gives away
	// access on every sale (unit "mb" with the bytes default 22020096 sold 21x
	// the access for the same money in the 2026-10 CDK integration). Warn
	// rather than refuse: the router must keep serving customers who already
	// paid, but the operator has to see this in logread.
	if err := config.ValidateUnitPricingForConfig(); err != nil {
		log.Printf("WARNING: unit/step_size mismatch — this router is mispricing access: %v", err)
	}
	// A mint that publishes a unit it does not issue is a different class: the
	// customer pays in a unit the gate then refuses, so value leaves and no
	// access arrives. Enforced in LoadConfig, which every boot goes through; the
	// step_size check above stays a warning because over-granting is survivable
	// and refusing to boot is not.
	// The Cobrador defaults are opt-out, not opt-in. A field that is absent is
	// a fresh/upgraded config that never made a choice, so it takes the new
	// default. A field that is present (even false) is an explicit choice and
	// is never overwritten.
	if raw, rawErr := decodeConfigPresence(data); rawErr == nil {
		if !raw.resellerMode {
			config.ResellerMode = defaultConfig.ResellerMode
		}
		if raw.upstreamWifi && !raw.vendorIEDiscovery {
			config.UpstreamWifi.VendorIEDiscovery = defaultConfig.UpstreamWifi.VendorIEDiscovery
		}
	}
	if config.ConfigVersion != defaultConfig.ConfigVersion {
		log.Printf("INFO: Config version %s → %s, migrating (preserving user settings)", config.ConfigVersion, defaultConfig.ConfigVersion)
		if backupErr := backupAndLog(filePath, configBackupDir, "config", config.ConfigVersion); backupErr != nil {
			log.Printf("WARN: Failed to backup config before migration (continuing): %v", backupErr)
		}
		applyBackedEntryUIDefault(defaultConfig)
		migrateConfig(&config, defaultConfig)
		return &config, SaveConfig(filePath, &config)
	}
	if profitShareErr != nil {
		return &config, SaveConfig(filePath, &config)
	}
	// A legacy/current-version config may omit transport intent fields (for
	// example wallet-backend-only upgrades). Populate only absent fields with
	// safe failover defaults, validate, and persist atomically before use.
	transportMigrated := false
	if config.TransportMode == "" {
		config.TransportMode = defaultConfig.TransportMode
		transportMigrated = true
	}
	if config.FIPSUnderlay == "" {
		config.FIPSUnderlay = defaultConfig.FIPSUnderlay
		transportMigrated = true
	}
	if config.FIPSScope == "" {
		config.FIPSScope = defaultConfig.FIPSScope
		transportMigrated = true
	}
	if config.MeshUnderlay == "" {
		config.MeshUnderlay = defaultConfig.MeshUnderlay
		transportMigrated = true
	}
	if err := ValidateNetworkIntent(config); err != nil {
		return nil, fmt.Errorf("invalid network configuration: %w", err)
	}
	if transportMigrated {
		return &config, SaveConfig(filePath, &config)
	}

	return &config, nil
}

type configPresence struct {
	resellerMode      bool
	upstreamWifi      bool
	vendorIEDiscovery bool
}

func decodeConfigPresence(data []byte) (configPresence, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return configPresence{}, err
	}
	p := configPresence{}
	_, p.resellerMode = top["reseller_mode"]
	if rawWifi, ok := top["upstream_wifi"]; ok {
		p.upstreamWifi = true
		var wifi map[string]json.RawMessage
		if err := json.Unmarshal(rawWifi, &wifi); err == nil {
			_, p.vendorIEDiscovery = wifi["vendor_ie_discovery"]
		}
	}
	return p, nil
}

func migrateConfig(config *Config, defaults *Config) {
	if config.UpstreamWifi.ScanIntervalSeconds == 0 {
		config.UpstreamWifi = defaults.UpstreamWifi
		log.Printf("INFO: Populated UpstreamWifi defaults (was missing in v%s)", config.ConfigVersion)
	}
	// v0.0.9 added the operator-settable network settings. An upgraded router
	// has neither key, so both land as empty strings: fill in the two that must
	// never be empty (the schema's enum values), and leave the two blank-means-
	// keep fields blank so the applier does not touch an existing private
	// network. A router that HAS declared them keeps its values.
	if config.PrivateEncryption == "" {
		config.PrivateEncryption = defaults.PrivateEncryption
		log.Printf("INFO: Populated private_encryption default (%s) on upgrade", defaults.PrivateEncryption)
	}
	if config.AdminAccess == "" {
		config.AdminAccess = defaults.AdminAccess
		log.Printf("INFO: Populated admin_access default (%s) on upgrade", defaults.AdminAccess)
	}
	// v0.0.10 adds the entry-UI switch. The declared default is the operator's
	// decision (board), but the effective mapping is release-gated: 99 honours
	// board only once the mode-aware 92 is installed (the D4 marker). The
	// defaults passed in therefore already carry the backed value (#928's
	// applyBackedEntryUIDefault): a router the feed never reached records luci,
	// the mapping its port table actually converged; a fully-vendored one
	// records board. An operator-declared value is kept as-is (ADR D4).
	if config.EntryUI == "" {
		config.EntryUI = defaults.EntryUI
		log.Printf("INFO: Populated entry_ui default (%s) on upgrade", defaults.EntryUI)
	}
	// The transport fields are defaults-only intent. Legacy configurations did
	// not choose an overlay or carrier, so migration records failover/direct/
	// disabled/none explicitly and never activates a network layer.
	if config.TransportMode == "" {
		config.TransportMode = defaults.TransportMode
	}
	if config.FIPSUnderlay == "" {
		config.FIPSUnderlay = defaults.FIPSUnderlay
	}
	if config.FIPSScope == "" {
		config.FIPSScope = defaults.FIPSScope
	}
	if config.MeshUnderlay == "" {
		config.MeshUnderlay = defaults.MeshUnderlay
	}
	config.ConfigVersion = defaults.ConfigVersion
	for i := range config.AcceptedMints {
		// Any non-canonical spelling, not just the one this migration was
		// originally written for: "sats", "Sats", " sat " and an unset value
		// all mean the satoshi unit. The advertisement is canonicalised
		// independently, so a config that was missed here still cannot put a
		// non-protocol unit on the wire.
		if canonical := CanonicalPriceUnit(config.AcceptedMints[i].PriceUnit); canonical != config.AcceptedMints[i].PriceUnit {
			log.Printf("INFO: Migrated price_unit %q to %q for mint %s",
				config.AcceptedMints[i].PriceUnit, canonical, config.AcceptedMints[i].URL)
			config.AcceptedMints[i].PriceUnit = canonical
		}
	}
}
