package config_manager

type FieldSchema struct {
	Name        string      `json:"name"`
	Type        string      `json:"type"`
	Description string      `json:"description,omitempty"`
	Default     interface{} `json:"default,omitempty"`
	Required    bool        `json:"required"`
	Enum        []string    `json:"enum,omitempty"`
	Min         interface{} `json:"min,omitempty"`
	Max         interface{} `json:"max,omitempty"`
	// MinLength/MaxLength bound a string field's length. An EMPTY value is
	// always allowed: for the fields that carry them (private_key), empty is
	// the documented "keep what the router has" sentinel, not a violation.
	MinLength int           `json:"min_length,omitempty"`
	MaxLength int           `json:"max_length,omitempty"`
	Children  []FieldSchema `json:"children,omitempty"`
	JSONKey   string        `json:"json_key"`
	Editable  bool          `json:"editable"`
	// Secret marks a field whose VALUE is never returned. A read path must emit
	// an empty value for it (and may emit nothing else), and a write path must
	// treat an empty incoming value as "unchanged" rather than "clear". The
	// board renders it as a password input and never prefills it.
	Secret bool `json:"secret,omitempty"`
	// ReadTier makes the read boundary explicit for every schema consumer:
	// public = returned to any signed caller (with secrets redacted),
	// owner_only = maintainer-only, write_only = value is never returned.
	ReadTier string `json:"read_tier"`
	// ConfirmationRequired marks a write that carries monetary or irreversible
	// side effects even after schema validation.
	ConfirmationRequired bool `json:"confirmation_required"`
	// Destructive marks a field whose change can remove existing configuration
	// or connectivity. No current config field is classified destructive.
	Destructive bool `json:"destructive"`
	// RuntimeApply states how a persisted value reaches runtime: live (the
	// service/CLI applies it without restart) or restart (daemon restart or an
	// explicit operator apply is required).
	RuntimeApply string `json:"runtime_apply"`
}

func GetConfigSchema() []FieldSchema {
	schema := []FieldSchema{
		{
			Name: "ConfigVersion", JSONKey: "config_version", Type: "string",
			Description: "Configuration file version", Default: "v0.0.11", Required: true, Editable: false,
		},
		{
			Name: "LogLevel", JSONKey: "log_level", Type: "string",
			Description: "Logging verbosity", Default: "info", Required: true, Editable: true,
			Enum: []string{"debug", "info", "warn", "error"},
		},
		{
			Name: "Metric", JSONKey: "metric", Type: "string",
			Description: "Metering metric type", Default: "bytes", Required: true, Editable: true,
			Enum: []string{"bytes", "milliseconds"},
		},
		{
			Name: "StepSize", JSONKey: "step_size", Type: "uint64",
			Description: "Step size in bytes (if metric=bytes) or milliseconds (if metric=milliseconds)", Default: uint64(22020096), Required: true, Editable: true,
		},
		{
			Name: "Margin", JSONKey: "margin", Type: "float64",
			Description: "Margin factor (0.0-1.0)", Default: 0.1, Required: false, Editable: true,
			Min: 0.0, Max: 1.0,
		},
		{
			Name: "ShowSetup", JSONKey: "show_setup", Type: "bool",
			Description: "Show setup wizard on first access", Default: true, Required: true, Editable: true,
		},
		{
			Name: "ResellerMode", JSONKey: "reseller_mode", Type: "bool",
			Description: "Buy upstream access from a peer and resell it to customers (reseller mode). On by default; turn it off to opt out.", Default: true, Required: true, Editable: true,
		},
		{
			Name: "AuthDelaySeconds", JSONKey: "auth_delay_seconds", Type: "int",
			Description: "Delay in seconds before authorizing MAC after payment (0 = immediate)", Default: 0, Required: false, Editable: true, Min: 0, Max: 300,
		},
		{
			Name: "RedirectURL", JSONKey: "redirect_url", Type: "string",
			Description: "URL to redirect clients to after payment (empty = no redirect)", Default: "", Required: false, Editable: true,
		},
		{
			Name: "AcceptedMints", JSONKey: "accepted_mints", Type: "array",
			Description: "List of accepted Cashu mints", Required: true, Editable: true,
			Children: []FieldSchema{
				{Name: "URL", JSONKey: "url", Type: "string", Description: "Mint URL", Required: true, Editable: true},
				{Name: "MinBalance", JSONKey: "min_balance", Type: "uint64", Description: "Minimum balance before auto-replenish (sats)", Default: uint64(64), Required: true, Editable: true},
				{Name: "BalanceTolerancePercent", JSONKey: "balance_tolerance_percent", Type: "uint64", Description: "Tolerance percentage for balance checks", Default: uint64(10), Required: true, Editable: true},
				{Name: "PayoutIntervalSeconds", JSONKey: "payout_interval_seconds", Type: "uint64", Description: "Seconds between payout rounds", Default: uint64(60), Required: true, Editable: true},
				{Name: "MinPayoutAmount", JSONKey: "min_payout_amount", Type: "uint64", Description: "Minimum payout amount in sats", Default: uint64(128), Required: true, Editable: true},
				{Name: "PricePerStep", JSONKey: "price_per_step", Type: "uint64", Description: "Price per step in sats", Default: uint64(1), Required: true, Editable: true, Min: uint64(1)},
				{Name: "PriceUnit", JSONKey: "price_unit", Type: "string", Description: "Price unit", Default: "sat", Required: true, Editable: true},
				{Name: "Unit", JSONKey: "unit", Type: "string", Description: "Currency unit this mint issues as it declares it on the wire (\"sat\", \"msat\", \"usd\", or an operator-issued custom unit such as \"mb\"/\"min\"). Empty means sat. A token in any other unit is refused rather than mispriced, so this must match the mint's actual keyset unit.", Default: "", Required: false, Editable: true},
				{Name: "MinPurchaseSteps", JSONKey: "purchase_min_steps", Type: "uint64", Description: "Minimum number of steps per purchase (clients reject min_steps=0; the parser also floors absent/0 to 1 for legacy configs)", Default: uint64(1), Required: true, Editable: true, Min: uint64(1)},
			},
		},
		{
			Name: "ProfitShare", JSONKey: "profit_share", Type: "array",
			Description: "Profit sharing configuration", Required: true, Editable: true,
			Children: []FieldSchema{
				{Name: "Factor", JSONKey: "factor", Type: "float64", Description: "Share ratio (0.0\u20131.0). All factors MUST sum to 1.0. Use 0.79 not 79\u2014this is a ratio, not a percentage.", Required: true, Editable: true, Min: 0.0, Max: 1.0},
				{Name: "Identity", JSONKey: "identity", Type: "string", Description: "Identity name from identities.json", Required: true, Editable: true},
			},
		},
		{
			Name: "Wallet", JSONKey: "wallet", Type: "object",
			Description: "Cashu wallet backend selection",
			Required:    true, Editable: true,
			Children: []FieldSchema{
				{Name: "Backend", JSONKey: "backend", Type: "string", Description: "Wallet backend: default = in-process gonuts wallet; cdk = the cdk-walletd sidecar daemon (AF_UNIX)", Default: "default", Required: true, Editable: true, Enum: []string{"default", "cdk"}},
				{Name: "Socket", JSONKey: "socket", Type: "string", Description: "AF_UNIX socket of the cdk-walletd sidecar (backend=cdk)", Default: "/var/run/cdk-walletd.sock", Required: true, Editable: true},
			},
		},
		{
			Name: "Update", JSONKey: "update", Type: "object",
			Description: "Release channel this router follows", Required: true, Editable: true,
			Children: []FieldSchema{
				{Name: "Channel", JSONKey: "channel", Type: "string", Description: "Release channel to follow: stable = tagged releases only; alpha = newest pre-release (pre/alpha/beta/rc) on the channel", Default: "stable", Required: true, Editable: true, Enum: []string{"stable", "alpha"}},
			},
		},
		{
			Name: "UpstreamDetector", JSONKey: "upstream_detector", Type: "object",
			Description: "Upstream gateway detector configuration", Required: true, Editable: true,
			Children: []FieldSchema{
				{Name: "ProbeTimeout", JSONKey: "probe_timeout", Type: "duration", Description: "Timeout for each probe", Default: "10s", Required: true, Editable: true},
				{Name: "ProbeRetryCount", JSONKey: "probe_retry_count", Type: "int", Description: "Number of probe retries", Default: 3, Required: true, Editable: true},
				{Name: "ProbeRetryDelay", JSONKey: "probe_retry_delay", Type: "duration", Description: "Delay between retries", Default: "2s", Required: true, Editable: true},
				{Name: "RequireValidSignature", JSONKey: "require_valid_signature", Type: "bool", Description: "Require valid NIP-70 signature", Default: true, Required: true, Editable: true},
				{Name: "IgnoreInterfaces", JSONKey: "ignore_interfaces", Type: "array", Description: "Interfaces to ignore", Default: []string{"lo", "docker0", "br-lan", "hostap0"}, Required: false, Editable: true, Children: []FieldSchema{{Type: "string"}}},
				{Name: "OnlyInterfaces", JSONKey: "only_interfaces", Type: "array", Description: "Only probe these interfaces (empty = all)", Default: []string{}, Required: false, Editable: true, Children: []FieldSchema{{Type: "string"}}},
				{Name: "DiscoveryTimeout", JSONKey: "discovery_timeout", Type: "duration", Description: "Deduplication window", Default: "5m0s", Required: true, Editable: true},
			},
		},
		{
			Name: "UpstreamSessionManager", JSONKey: "upstream_session_manager", Type: "object",
			Description: "Upstream session manager configuration", Required: true, Editable: true,
			Children: []FieldSchema{
				{Name: "MaxPricePerMillisecond", JSONKey: "max_price_per_millisecond", Type: "float64", Description: "Max sats per millisecond", Default: 0.002777777778, Required: true, Editable: true},
				{Name: "MaxPricePerByte", JSONKey: "max_price_per_byte", Type: "float64", Description: "Max sats per byte", Default: 0.00003725782414, Required: true, Editable: true},
				{
					Name: "Trust", JSONKey: "trust", Type: "object", Description: "Trust policy", Required: true, Editable: true,
					Children: []FieldSchema{
						{Name: "DefaultPolicy", JSONKey: "default_policy", Type: "string", Description: "Default trust policy", Default: "trust_all", Required: true, Editable: true, Enum: []string{"trust_all", "trust_none"}},
						{Name: "Allowlist", JSONKey: "allowlist", Type: "array", Description: "Trusted pubkeys", Default: []string{}, Required: false, Editable: true, Children: []FieldSchema{{Type: "string"}}},
						{Name: "Blocklist", JSONKey: "blocklist", Type: "array", Description: "Blocked pubkeys", Default: []string{}, Required: false, Editable: true, Children: []FieldSchema{{Type: "string"}}},
					},
				},
				{
					Name: "Sessions", JSONKey: "sessions", Type: "object", Description: "Session settings", Required: true, Editable: true,
					Children: []FieldSchema{
						{Name: "PreferredSessionIncrementsMilliseconds", JSONKey: "preferred_session_increments_milliseconds", Type: "uint64", Description: "Preferred time session increment (ms)", Default: uint64(60000), Required: true, Editable: true},
						{Name: "PreferredSessionIncrementsBytes", JSONKey: "preferred_session_increments_bytes", Type: "uint64", Description: "Preferred data session increment (bytes)", Default: uint64(2500000000), Required: true, Editable: true},
						{Name: "MillisecondRenewalOffset", JSONKey: "millisecond_renewal_offset", Type: "uint64", Description: "Renew this many ms before expiry", Default: uint64(10000), Required: true, Editable: true},
						{Name: "BytesRenewalOffset", JSONKey: "bytes_renewal_offset", Type: "uint64", Description: "Renew this many bytes before limit", Default: uint64(1225000000), Required: true, Editable: true},
					},
				},
				{
					Name: "UsageTracking", JSONKey: "usage_tracking", Type: "object", Description: "Usage tracking settings", Required: true, Editable: true,
					Children: []FieldSchema{
						{Name: "DataMonitoringInterval", JSONKey: "data_monitoring_interval", Type: "duration", Description: "How often to check data usage", Default: "500ms", Required: true, Editable: true},
					},
				},
			},
		},
		{
			Name: "UpstreamWifi", JSONKey: "upstream_wifi", Type: "object",
			Description: "Upstream WiFi scanning and selection configuration", Required: true, Editable: true,
			Children: []FieldSchema{
				{Name: "ScanIntervalSeconds", JSONKey: "scan_interval_seconds", Type: "int", Description: "Seconds between full WiFi scans", Default: 300, Required: true, Editable: true, Min: 10, Max: 3600},
				{Name: "FastCheckSeconds", JSONKey: "fast_check_seconds", Type: "int", Description: "Seconds between fast signal checks", Default: 30, Required: true, Editable: true, Min: 5, Max: 300},
				{Name: "LostThreshold", JSONKey: "lost_threshold", Type: "int", Description: "Consecutive fast-check failures before marking as lost", Default: 2, Required: true, Editable: true, Min: 1, Max: 10},
				{Name: "HysteresisDB", JSONKey: "hysteresis_db", Type: "int", Description: "Signal hysteresis in dB to prevent flapping", Default: 12, Required: true, Editable: true, Min: 0, Max: 30},
				{Name: "SignalFloor", JSONKey: "signal_floor", Type: "int", Description: "Minimum signal strength in dBm to consider a network usable", Default: -85, Required: true, Editable: true, Min: -100, Max: -30},
				{Name: "BlacklistTTLMinutes", JSONKey: "blacklist_ttl_minutes", Type: "int", Description: "Minutes before a blacklisted network is retried", Default: 60, Required: true, Editable: true, Min: 1, Max: 1440},
				{Name: "EmergencyPenalty", JSONKey: "emergency_penalty", Type: "int", Description: "Penalty score added on emergency disconnect", Default: 20, Required: true, Editable: true, Min: 0, Max: 100},
				{Name: "MaxConsecutiveFailures", JSONKey: "max_consecutive_failures", Type: "int", Description: "Consecutive failures before emergency scan", Default: 3, Required: true, Editable: true, Min: 1, Max: 20},
				{Name: "SwitchCooldownMinutes", JSONKey: "switch_cooldown_minutes", Type: "int", Description: "Minimum minutes between network switches", Default: 10, Required: true, Editable: true, Min: 1, Max: 120},
				{Name: "StartupGraceSeconds", JSONKey: "startup_grace_seconds", Type: "int", Description: "Grace period on startup before scoring", Default: 90, Required: true, Editable: true, Min: 10, Max: 600},
				{Name: "PostSwitchWaitSeconds", JSONKey: "post_switch_wait_seconds", Type: "int", Description: "Seconds to wait after a switch before scoring", Default: 5, Required: true, Editable: true, Min: 1, Max: 60},
				{Name: "DHCPTimeoutSeconds", JSONKey: "dhcp_timeout_seconds", Type: "int", Description: "Timeout for DHCP after connecting to a network", Default: 180, Required: true, Editable: true, Min: 10, Max: 600},
				{Name: "ManualPauseSeconds", JSONKey: "manual_pause_seconds", Type: "int", Description: "Seconds to pause scanning after manual intervention", Default: 120, Required: true, Editable: true, Min: 10, Max: 600},
				{Name: "VendorIEDiscovery", JSONKey: "vendor_ie_discovery", Type: "bool", Description: "Discover nearby TollGate peers through unsigned 802.11 vendor IEs. Disabled by default; enable to opt in. Signed advertisements remain authoritative.", Default: false, Required: false, Editable: true},
			},
		},
		{
			Name: "SSIDSuffix", JSONKey: "ssid_suffix", Type: "string",
			Description: "Suffix appended to both the guest (!<brand>-<suffix>) and private (Private-<operator>-<suffix>) SSIDs. Empty uses the router's stored four-character device code, which is the default and keeps the suffix stable across reinstalls. A custom value renames both networks and disconnects current clients; it does not change the hostname or TLS identity.",
			Default:     "", Required: false, Editable: true,
			MaxLength: 12,
		},
		{
			Name: "PrivateSSIDOperator", JSONKey: "private_ssid_operator", Type: "string",
			Description: "Operator token in the private SSID (Private-<operator>-<suffix>). All TollGate operators share c08r4d0r — a shared pseudonym from cobrador, Spanish and Portuguese for “fee collector.” Empty keeps the stored token; a brand build can override the default. Changing it renames the private network only.",
			Default:     "", Required: false, Editable: true,
			MaxLength: 32,
		},
		{
			Name: "PrivateSSID", JSONKey: "private_ssid", Type: "string",
			Description: "Private network (management) SSID. Empty keeps the SSID the router minted at setup. Written to both private radios.",
			Default:     "", Required: false, Editable: true,
		},
		{
			Name: "PrivateKey", JSONKey: "private_key", Type: "string",
			Description: "Private network WPA passphrase (8-63 characters). Empty keeps the passphrase the router already has. Write-only: the value is never returned by any read path.",
			Default:     "", Required: false, Editable: true, Secret: true,
			MinLength: 8, MaxLength: 63,
		},
		{
			Name: "PrivateEncryption", JSONKey: "private_encryption", Type: "string",
			Description: "Private network encryption. psk2+ccmp is WPA2-AES (default); psk2+tkip+ccmp adds the legacy TKIP cipher; psk-mixed+ccmp also accepts WPA1 clients. SAE/WPA3 is deliberately absent: the shipped wpad has no SAE support, so offering it would take the management network down.",
			Default:     "psk2+ccmp", Required: true, Editable: true,
			Enum: []string{"psk2+ccmp", "psk2+tkip+ccmp", "psk-mixed+ccmp"},
		},
		{
			Name: "AdminAccess", JSONKey: "admin_access", Type: "string",
			Description: "Which network may reach the administration surfaces (board :8090/:8443 and LuCI :8080/:443). br-private = the private SSID only; br-mgmt = the wired management bridge only; both = either (default, which changes nothing until br-mgmt exists); loopback-only = nothing off the router. The guest bridge is never in scope.",
			Default:     "both", Required: true, Editable: true,
			Enum: []string{"br-private", "br-mgmt", "both", "loopback-only"},
		},
		{
			Name: "PaidBridge", JSONKey: "paid_bridge", Type: "string",
			Description: "Bridge device that carries paid/captive clients (for example br-lan on the stock layout or br-tollgate on an isolated one). Published so management clients and the NDS fragment never hardcode a bridge name. Empty means derive it from the paid AP's network at install time; this is a device name, not a UCI network name.",
			Default:     "", Required: false, Editable: true,
		},
		{
			Name: "EntryUI", JSONKey: "entry_ui", Type: "string",
			Description: "Which UI answers the router's entry ports (:8080 over HTTP and :443 over HTTPS). board = the TollGate board answers https://<hostname>.lan/ and LuCI moves to :8090/:8443 (the default); luci = LuCI answers the entry pair and the board stays on :8090/:8443, the mapping shipped before 0.6.0. The two packages that write the listeners are released separately, so a router carrying only the first half keeps serving the legacy mapping: a value you set is recorded as-is, and the populated default is luci until the board-side writer is installed (the marker gate, #928).",
			Default:     "board", Required: true, Editable: true,
			Enum: []string{"board", "luci"},
		},
		{
			Name: "TransportMode", JSONKey: "transport_mode", Type: "string",
			Description: "Desired transport composition. failover is the safe default; effective mode is computed from capability probes and is never silently persisted.",
			Default:     TransportModeFailover, Required: true, Editable: true,
			Enum: []string{TransportModeFailover, TransportModeMPTCP, TransportModeFIPS, TransportModeMPTCPFIPS},
		},
		{
			Name: "FIPSUnderlay", JSONKey: "fips_underlay", Type: "string",
			Description: "FIPS UDP underlay. direct keeps the direct-IP fallback; udp_over_bond is valid only with mptcp_fips and remains capability-gated.",
			Default:     FIPSUnderlayDirect, Required: true, Editable: true,
			Enum: []string{FIPSUnderlayDirect, FIPSUnderlayUDPOverBond},
		},
		{
			Name: "FIPSScope", JSONKey: "fips_scope", Type: "string",
			Description: "Whether FIPS overlay intent is disabled or enabled. FIPS owns overlay identity, encryption, peer selection, and routing; it does not turn MPTCP into mesh routing.",
			Default:     FIPSScopeDisabled, Required: true, Editable: true,
			Enum: []string{FIPSScopeDisabled, FIPSScopeOverlay},
		},
		{
			Name: "MeshUnderlay", JSONKey: "mesh_underlay", Type: "string",
			Description: "Optional lab-only physical underlay for FIPS modes. It never carries the captive portal at L2 and is not a substitute for FIPS overlay routing.",
			Default:     MeshUnderlayNone, Required: true, Editable: true,
			Enum: []string{MeshUnderlayNone, MeshUnderlay80211s},
		},
		{
			Name: "MultiWAN", JSONKey: "multi_wan", Type: "object", Description: "Optional multi-uplink policy intent; omission leaves existing behavior unchanged. Validation and derivation do not apply router configuration.", Editable: true,
			Children: []FieldSchema{
				{Name: "Enabled", JSONKey: "enabled", Type: "bool", Description: "Enable multi-WAN policy intent.", Editable: true},
				{Name: "Engine", JSONKey: "engine", Type: "string", Description: "Policy engine targeted by derived configuration.", Enum: []string{"mwan3", "mptcp_bond"}, Editable: true},
				{Name: "DefaultObjective", JSONKey: "default_objective", Type: "string", Description: "ID of the default objective, referencing objectives.", Editable: true},
				{Name: "AllowChange", JSONKey: "allow_change", Type: "string", Description: "Whether the buyer may change objective for the next session.", Enum: []string{"next_session", "never"}, Editable: true},
				{Name: "MarkBase", JSONKey: "mark_base", Type: "string", Description: "Hexadecimal base for policy marks; validated for reserved-bit conflicts by the policy consumer.", Editable: true},
				{Name: "HealthCheck", JSONKey: "health_check", Type: "object", Description: "Uplink reachability thresholds.", Editable: true, Children: []FieldSchema{
					{Name: "IntervalS", JSONKey: "interval_s", Type: "int", Description: "Seconds between health checks.", Min: 1, Editable: true},
					{Name: "Down", JSONKey: "down", Type: "int", Description: "Consecutive failed checks before declaring an uplink down.", Min: 1, Editable: true},
					{Name: "Up", JSONKey: "up", Type: "int", Description: "Consecutive successful checks before declaring an uplink up.", Min: 1, Editable: true},
					{Name: "TrackIPs", JSONKey: "track_ips", Type: "array", Description: "IP addresses probed to determine uplink reachability.", Editable: true},
				}},
				{Name: "Sampler", JSONKey: "sampler", Type: "object", Description: "Measurement sampling window.", Editable: true, Children: []FieldSchema{
					{Name: "WindowS", JSONKey: "window_s", Type: "int", Description: "Rolling sample window in seconds.", Min: 1, Editable: true},
					{Name: "MinSamples", JSONKey: "min_samples", Type: "int", Description: "Minimum samples needed for a measurement.", Min: 1, Editable: true},
				}},
				{Name: "Eligibility", JSONKey: "eligibility", Type: "object", Description: "Thresholds for uplink eligibility and policy weights.", Editable: true, Children: []FieldSchema{
					{Name: "MinSamples", JSONKey: "min_samples", Type: "int", Description: "Minimum samples before an uplink is eligible.", Min: 1, Editable: true},
					{Name: "MaxLossPct", JSONKey: "max_loss_pct", Type: "float64", Description: "Maximum eligible packet loss percentage.", Min: 0.0, Max: 100.0, Editable: true},
					{Name: "WeightMax", JSONKey: "weight_max", Type: "int", Description: "Maximum normalized uplink weight.", Min: 1, Max: 256, Editable: true},
				}},
				{Name: "Uplinks", JSONKey: "uplinks", Type: "array", Description: "Available uplinks, identified by unique IDs.", Editable: true, Children: []FieldSchema{
					{Name: "ID", JSONKey: "id", Type: "string", Description: "Stable unique uplink identifier.", Editable: true},
					{Name: "Label", JSONKey: "label", Type: "string", Description: "Operator-facing uplink label.", Editable: true},
					{Name: "Source", JSONKey: "source", Type: "string", Description: "Origin of uplink availability and cost information.", Enum: []string{"tollgate", "plain"}, Editable: true},
					{Name: "Cost", JSONKey: "cost", Type: "object", Description: "Optional known cost; omission means unknown, not free.", Editable: true, Children: []FieldSchema{
						{Name: "Value", JSONKey: "value", Type: "float64", Description: "Non-negative uplink cost in the declared unit.", Min: 0.0, Editable: true},
						{Name: "Unit", JSONKey: "unit", Type: "string", Description: "Cost unit normalized at measured rate; flat_month is not comparable.", Enum: []string{"sats_gib", "sats_mib", "sats_min", "flat_month"}, Editable: true},
					}},
				}},
				{Name: "Objectives", JSONKey: "objectives", Type: "array", Description: "Named policies; the default objective references one ID.", Editable: true, Children: []FieldSchema{
					{Name: "ID", JSONKey: "id", Type: "string", Description: "Stable unique objective identifier.", Editable: true},
					{Name: "Label", JSONKey: "label", Type: "string", Description: "Operator-facing objective label.", Editable: true},
					{Name: "Mode", JSONKey: "mode", Type: "string", Description: "Objective policy selection mode.", Enum: []string{"balanced", "cost", "speed"}, Editable: true},
					{Name: "WeightOverride", JSONKey: "weight_override", Type: "object", Description: "Optional map of uplink IDs to non-negative integer weights, bounded by eligibility.weight_max.", Editable: true},
				}},
			},
		},
		{
			Name: "MPTCPBonding", JSONKey: "mptcp_bonding", Type: "object",
			Description: "Optional MPTCP multi-WAN bond. Disabled by default; " +
				"enabling it registers uplink addresses as MPTCP subflow endpoints.",
			Required: false, Editable: true,
			Children: []FieldSchema{
				{Name: "Enabled", JSONKey: "enabled", Type: "bool", Description: "Enable the MPTCP bond on this node", Default: false, Required: true, Editable: true},
				{Name: "Policy", JSONKey: "policy", Type: "string", Description: "When the bond is used", Default: "guest_only", Required: false, Editable: true, Enum: []string{"guest_only", "all"}},
				{Name: "Server", JSONKey: "server", Type: "string", Description: "Peer endpoint host:port", Default: "", Required: false, Editable: true},
				{Name: "Method", JSONKey: "method", Type: "string", Description: "Cipher suite", Default: "chacha20-ietf-poly1305", Required: false, Editable: true},
				{Name: "Password", JSONKey: "password", Type: "string", Description: "Shared secret for the bond (sensitive)", Default: "", Required: false, Editable: true, Secret: true},
				{
					Name: "Uplinks", JSONKey: "uplinks", Type: "array",
					Description: "Uplink interfaces to register as subflow endpoints", Required: false, Editable: true,
					Children: []FieldSchema{
						{Name: "Interface", JSONKey: "interface", Type: "string", Description: "Interface name", Default: "", Required: true, Editable: true},
						{Name: "Address", JSONKey: "address", Type: "string", Description: "Address to advertise (optional; learned at runtime if empty)", Required: false, Editable: true},
					},
				},
				{Name: "Transport", JSONKey: "transport", Type: "string", Description: "Bond far-end shape. proxy-terminated is NAT-safe; advertised-address requires the peer to reach advertised uplink addresses.", Default: "advertised-address", Required: false, Editable: true, Enum: []string{"advertised-address", "proxy-terminated"}},
				{Name: "Subflows", JSONKey: "subflows", Type: "int", Description: "Subflow ceiling; must cover the uplink count", Default: 8, Required: false, Editable: true, Min: 1, Max: 64},
				{Name: "SteeringCIDR", JSONKey: "steering_cidr", Type: "string", Description: "Client networks whose traffic is steered over the bond", Default: "", Required: false, Editable: true},
				{Name: "SocksPort", JSONKey: "socks_port", Type: "int", Description: "Local SOCKS port", Default: 1081, Required: false, Editable: true, Min: 1, Max: 65535},
				{Name: "TproxyPort", JSONKey: "tproxy_port", Type: "int", Description: "Transparent proxy port", Default: 1082, Required: false, Editable: true, Min: 1, Max: 65535},
				{Name: "FwMark", JSONKey: "fwmark", Type: "string", Description: "Firewall mark for policy routing", Default: "0x1", Required: false, Editable: true},
				{Name: "FwMarkTable", JSONKey: "fwmark_table", Type: "int", Description: "Routing table for marked traffic", Default: 100, Required: false, Editable: true, Min: 1, Max: 9999},
			},
		},
		{
			Name: "Mining", JSONKey: "mining", Type: "object",
			Description: "Optional opt-in proof-of-work tariff / ehash settlement layer. Disabled by default and independent of the base TollGate path: mining.enabled=false changes nothing. Stratum V1 is the pure-Go proxy with local share accounting (no mint, no bearer token); Stratum V2 delegates to an external SV2/ehash translator + CDK wallet sidecar. Secrets stay outside the repo (pool_password is write-only).",
			Required:    false, Editable: true,
			Children: []FieldSchema{
				{Name: "Enabled", JSONKey: "enabled", Type: "bool", Description: "Enable the opt-in mining backend (default false)", Default: false, Required: false, Editable: true},
				{Name: "Backend", JSONKey: "backend", Type: "string", Description: "Mining backend: stratum_v1 = pure-Go Stratum V1 proxy + local share tariff; stratum_v2 = external Stratum V2 ehash translator + CDK wallet sidecar", Default: "stratum_v1", Required: false, Editable: true, Enum: []string{"stratum_v1", "stratum_v2"}},
				{Name: "PoolMode", JSONKey: "pool_mode", Type: "string", Description: "Operator-selected upstream payout model. shared, pplns, and solo are labels only: choose an explicit endpoint and worker separately; custom is for another documented pool mode.", Default: "custom", Required: false, Editable: true, Enum: []string{"custom", "shared", "pplns", "solo"}},
				{Name: "ListenPort", JSONKey: "listen_port", Type: "int", Description: "TCP port the local Stratum proxy/sidecar bridge listens on (default 3333)", Default: 3333, Required: false, Editable: true, Min: 1, Max: 65535},
				{Name: "UpstreamPool", JSONKey: "upstream_pool", Type: "string", Description: "Upstream Stratum V1 pool host:port (plaintext/local proxy endpoint; credentials stay in pool_password/OpenBao)", Default: "", Required: false, Editable: true},
				{Name: "PoolWorker", JSONKey: "pool_worker", Type: "string", Description: "Upstream pool worker name (for example router.default; no password)", Default: "", Required: false, Editable: true},
				{Name: "PoolPassword", JSONKey: "pool_password", Type: "string", Description: "Upstream pool password (sensitive; write-only, injected at deploy time)", Default: "", Required: false, Editable: true, Secret: true},
				{
					Name: "StratumV1", JSONKey: "stratum_v1", Type: "object",
					Description: "Stratum V1 proxy and local-session credit tariff", Required: false, Editable: true,
					Children: []FieldSchema{
						{Name: "CreditBytesPerDifficulty", JSONKey: "credit_bytes_per_difficulty", Type: "uint64", Description: "Bytes credited per unit of accepted share difficulty (0 disables byte credit)", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "CreditMillisPerDifficulty", JSONKey: "credit_millis_per_difficulty", Type: "uint64", Description: "Milliseconds credited per unit of accepted share difficulty (0 disables time credit)", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "MinShareDifficulty", JSONKey: "min_share_difficulty", Type: "float64", Description: "Minimum pool difficulty a share must carry before it earns credit", Default: 1.0, Required: false, Editable: true, Min: 0.0, Max: 1e9},
						{Name: "MaxSessionCreditBytes", JSONKey: "max_session_credit_bytes", Type: "uint64", Description: "Maximum cumulative bytes credited per client MAC (0 = no local cap)", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "MaxSessionCreditMillis", JSONKey: "max_session_credit_millis", Type: "uint64", Description: "Maximum cumulative milliseconds credited per client MAC (0 = no local cap)", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "AllowPreauthStratum", JSONKey: "allow_preauth_stratum", Type: "bool", Description: "Open only the configured Stratum proxy port in NDS's pre-auth allow-list so unpaid clients can earn a throttled session by submitting shares (all other pre-auth traffic stays gated)", Default: false, Required: false, Editable: true},
						{Name: "ValidateShares", JSONKey: "validate_shares", Type: "bool", Description: "Locally validate the share header hash against the tracked job/difficulty before crediting a pool-accepted submit", Default: true, Required: false, Editable: true},
					},
				},
				{
					Name: "StratumV2", JSONKey: "stratum_v2", Type: "object",
					Description: "Stratum V2 ehash / CDK sidecar bridge configuration (no keys here)", Required: false, Editable: true,
					Children: []FieldSchema{
						{Name: "EhashMintURL", JSONKey: "ehash_mint_url", Type: "string", Description: "Ehash-capable Cashu mint URL accepted by the sidecar (never a mint secret)", Default: "", Required: false, Editable: true},
						{Name: "MintKeysetID", JSONKey: "mint_keyset_id", Type: "string", Description: "Optional ehash mint keyset id to pin", Default: "", Required: false, Editable: true},
						{Name: "Unit", JSONKey: "unit", Type: "string", Description: "Ehash token unit (for example ehash or an epoch unit)", Default: "ehash", Required: false, Editable: true},
						{Name: "PoolNoisePubkey", JSONKey: "pool_noise_pubkey", Type: "string", Description: "Optional expected Stratum V2 pool Noise static public key", Default: "", Required: false, Editable: true},
						{Name: "CDKSocket", JSONKey: "cdk_socket", Type: "string", Description: "AF_UNIX socket of the cdk-walletd sidecar used for ehash tokens", Default: "/var/run/cdk-walletd.sock", Required: false, Editable: true},
						{Name: "SidecarSocket", JSONKey: "sidecar_socket", Type: "string", Description: "AF_UNIX socket of the external SV2/ehash translator sidecar", Default: "/var/run/tollgate-sv2-sidecar.sock", Required: false, Editable: true},
						{Name: "MaxSettlementSats", JSONKey: "max_settlement_sats", Type: "uint64", Description: "Hard cap for one ehash settlement in sats. Required and enforced by the sidecar when stratum_v2 is enabled.", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "MaxDailySettlementSats", JSONKey: "max_daily_settlement_sats", Type: "uint64", Description: "Hard aggregate daily ehash settlement cap in sats. Required and enforced by the sidecar when stratum_v2 is enabled.", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "MaxFeeSats", JSONKey: "max_fee_sats", Type: "uint64", Description: "Hard maximum fee for one ehash settlement in sats. Required and enforced by the sidecar when stratum_v2 is enabled.", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "StopOnUnknown", JSONKey: "stop_on_unknown", Type: "bool", Description: "Require the sidecar to disable settlement after an ambiguous or unknown outcome; automatic retries remain forbidden.", Default: false, Required: false, Editable: true},
					},
				},
			},
		},
		{
			Name: "ClosingMintMigration", JSONKey: "closing_mint_migration", Type: "object",
			Description: "Guarded migration of funds held at a closing/sunset Cashu mint (opt-in auto_migrate; destination defaults to owner lightning_address)", Required: false, Editable: true,
			Children: []FieldSchema{
				{Name: "AutoMigrate", JSONKey: "auto_migrate", Type: "bool", Description: "Automatically attempt melt migration when a mint is classified closing and holds balance > 0 (default false; opt-in)", Required: false, Editable: true},
				{Name: "DryRun", JSONKey: "dry_run", Type: "bool", Description: "Simulate closing-mint migration without moving funds (default false)", Required: false, Editable: true},
				{Name: "MaxFeeSats", JSONKey: "max_fee_sats", Type: "uint64", Description: "Maximum melt fee reserve in sats (0 = default guard: min(amount, 10 sats + 10%))", Default: uint64(0), Required: false, Editable: true},
				{Name: "PayoutLightningAddress", JSONKey: "payout_lightning_address", Type: "string", Description: "Lightning address receiving migrated funds (empty = owner identity lightning_address)", Default: "", Required: false, Editable: true},
			},
		},
		{
			Name: "Publishing", JSONKey: "publishing", Type: "object",
			Description: "Optional coarse aggregate publication. Disabled by default; never includes exact location, user traffic, credentials, or topology disclosure.", Required: false, Editable: true,
			Children: []FieldSchema{
				{Name: "Enabled", JSONKey: "enabled", Type: "bool", Description: "Enable optional coarse aggregate publishing (default false)", Default: false, Required: false, Editable: true},
				{Name: "Endpoint", JSONKey: "endpoint", Type: "string", Description: "HTTPS endpoint receiving coarse aggregate payloads (empty = disabled/unconfigured)", Default: "", Required: false, Editable: true},
				{Name: "IntervalSeconds", JSONKey: "interval_seconds", Type: "int", Description: "Minimum seconds between aggregate publications", Default: 300, Required: false, Editable: true, Min: 60, Max: 86400},
			},
		},
		{
			Name: "MaintainerNpub", JSONKey: "maintainer_npub", Type: "string",
			Description: "The maintainer's Nostr public key (bech32 npub1…). Authorizes CVM control-plane write tools and is the discovery key the maintainer dashboard subscribes to, so one npub finds every tollgate it owns. Empty = unclaimed: the router still serves customers but cannot be managed remotely and appears in no fleet view.",
			Default:     "", Required: false, Editable: true,
			// An npub1 key is 63 characters. The bound is a cheap shape gate
			// ahead of the bech32 decode so a pasted blob is refused with a
			// length message rather than a decode error.
			MaxLength: 80,
		},
		{
			Name: "Ingress", JSONKey: "ingress", Type: "object",
			Description: "Declared publish intent: the one local service this router would like to expose, and how. Disabled by default. The module DECLARES and SHOWS; it never writes uci, installs a firewall rule or opens a listener, and it is not an ACME client — conwrt renders the ddns-scripts section and the port forward, and OpenTollGate/tollgate-ingress owns the provider/DNS/certificate path and the external probe. See docs/architecture/public-ingress-decision.md.",
			Required:    false, Editable: true,
			Children: []FieldSchema{
				{Name: "Enabled", JSONKey: "enabled", Type: "bool", Description: "Declare that this router should publish a service (default false). Nothing acts on it in this module: it is the intent a sibling renderer consumes via `tollgate ingress plan`.", Default: false, Required: false, Editable: true},
				{
					Name: "Service", JSONKey: "service", Type: "object",
					Description: "The service to publish. Carries no credential: the provider password/token stays in the renderer's own protected storage, never in this intent.", Required: false, Editable: true,
					Children: []FieldSchema{
						{Name: "Hostname", JSONKey: "hostname", Type: "string", Description: "FQDN the dynamic-DNS record keeps pointed at this router (for example home.example.com). A shape gate only: whether the name resolves here is what the external probe answers.", Default: "", Required: false, Editable: true, MaxLength: 253},
						{Name: "Provider", JSONKey: "provider", Type: "string", Description: "Dynamic-DNS provider, matching the ddns-scripts service names the conwrt `ddns` use case maps. custom takes update_url instead of a mapped service name.", Default: "", Required: false, Editable: true, Enum: IngressProviders()},
						{Name: "UpdateURL", JSONKey: "update_url", Type: "string", Description: "Provider update URL, used only when provider=custom. Must be https. A URL, not a credential.", Default: "", Required: false, Editable: true, MaxLength: 512},
						{Name: "WANInterface", JSONKey: "wan_interface", Type: "string", Description: "Uplink interface whose address the hostname should follow (for example wan or wan6). Empty means the renderer decides from the router's actual uplink.", Default: "", Required: false, Editable: true, MaxLength: 32},
						{Name: "IPVersion", JSONKey: "ip_version", Type: "string", Description: "Address family to publish on. both requires the renderer to keep two records in step.", Default: "", Required: false, Editable: true, Enum: []string{IngressIPVersionIPv4, IngressIPVersionIPv6, IngressIPVersionBoth}},
						{Name: "Protocol", JSONKey: "protocol", Type: "string", Description: "Transport the forward carries.", Default: "", Required: false, Editable: true, Enum: []string{IngressProtocolTCP, IngressProtocolUDP}},
						{Name: "ExternalPort", JSONKey: "external_port", Type: "int", Description: "Port the outside connects to. Never one of this router's own control surfaces (:2121 discovery, :8090/:8443 admin board, :8080/:443 LuCI); the plan refuses those.", Default: 0, Required: false, Editable: true, Min: 0, Max: 65535},
						{Name: "InternalAddress", JSONKey: "internal_address", Type: "string", Description: "LAN service the port forwards to. May be a name: the safety rails are checked against what it RESOLVES to, never against this string.", Default: "", Required: false, Editable: true, MaxLength: 253},
						{Name: "InternalPort", JSONKey: "internal_port", Type: "int", Description: "Port on the internal service. Never one of this router's own control surfaces; the plan refuses those.", Default: 0, Required: false, Editable: true, Min: 0, Max: 65535},
						{Name: "TLS", JSONKey: "tls", Type: "string", Description: "TLS intent for the published service: none = plaintext; operator_supplied = the operator installs the certificate; request = the operator wants a certificate issued. Issuing it is the sibling's job — this module is not an ACME client.", Default: "", Required: false, Editable: true, Enum: []string{IngressTLSNone, IngressTLSOperatorSupplied, IngressTLSRequest}},
					},
				},
			},
		},
	}
	return annotateFieldCapabilities(schema, "")
}

func GetIdentitiesSchema() []FieldSchema {
	return []FieldSchema{
		{
			Name: "ConfigVersion", JSONKey: "config_version", Type: "string",
			Description: "Identities file version", Default: "v0.0.1", Required: true, Editable: false,
		},
		{
			Name: "OwnedIdentities", JSONKey: "owned_identities", Type: "array",
			Description: "Identities with private keys (managed by the system)", Required: true, Editable: false,
			Children: []FieldSchema{
				{Name: "Name", JSONKey: "name", Type: "string", Description: "Identity name", Required: true, Editable: false},
				{Name: "PrivateKey", JSONKey: "privatekey", Type: "string", Description: "Nostr private key (sensitive)", Required: true, Editable: false},
			},
		},
		{
			Name: "PublicIdentities", JSONKey: "public_identities", Type: "array",
			Description: "Public identities for profit sharing and trust", Required: true, Editable: true,
			Children: []FieldSchema{
				{Name: "Name", JSONKey: "name", Type: "string", Description: "Identity name", Required: true, Editable: true},
				{Name: "PubKey", JSONKey: "pubkey", Type: "string", Description: "Nostr public key — not currently used for payouts (lightning_address is used instead)", Required: false, Editable: true},
				{Name: "LightningAddress", JSONKey: "lightning_address", Type: "string", Description: "Lightning address for payouts", Required: false, Editable: true},
			},
		},
	}
}
