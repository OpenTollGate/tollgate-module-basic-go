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
}

func GetConfigSchema() []FieldSchema {
	return []FieldSchema{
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
				{Name: "VendorIEDiscovery", JSONKey: "vendor_ie_discovery", Type: "bool", Description: "Discover nearby TollGate peers through the 802.11 vendor IE. On by default; turn it off to opt out.", Default: true, Required: false, Editable: true},
				{Name: "BondedSTANames", JSONKey: "bonded_sta_names", Type: "array", Description: "wifi-iface sections owned by an MPTCP bond; the single-STA manager must not disable or overwrite them.", Default: []string{}, Required: false, Editable: true, Children: []FieldSchema{{Type: "string"}}},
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
			Description: "Operator token in the private SSID (Private-<operator>-<suffix>). Empty keeps the stored operator token; the default is c08r4d0r (leetspeak for cobrador, Spanish for the person who collects the toll). A brand build can set this default, and an operator can override it here. Changing it renames the private network only.",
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
			Name: "StealthMode", JSONKey: "stealth_mode", Type: "bool",
			Description: "Hide the TollGate guest SSID (stealth mode): the captive-portal APs stop broadcasting their SSID, while the private management network and all TollGate services stay unchanged. Hidden SSIDs are obfuscation, not security. Default false.",
			Default:     false, Required: false, Editable: true,
		},
		{
			Name: "StealthSSIDMode", JSONKey: "stealth_ssid_mode", Type: "string",
			Description: "Guest SSID naming strategy: branded keeps !<brand>-<suffix>; blend suggests ordinary-looking names offline; custom records an operator-chosen name. Suggestions are NEVER auto-applied: choose one or type guest_ssid explicitly. Blend-in names do not copy neighbours, impersonate ISPs, or derive from identity keys.",
			Default:     "branded", Required: false, Editable: true,
			Enum: []string{"branded", "blend", "custom"},
		},
		{
			Name: "GuestSSID", JSONKey: "guest_ssid", Type: "string",
			Description: "Explicit guest SSID selection (1-32 bytes). Empty keeps the generated branded name. Setting this applies it to the TollGate guest APs and reloads Wi-Fi; the private management SSID is never touched. Refuses TollGate/Archipelago brand names, Private-* names and the private SSID. Hidden SSIDs remain obfuscation, not security.",
			Default:     "", Required: false, Editable: true,
			MaxLength: 32,
		},
		{
			Name: "TransportMode", JSONKey: "transport_mode", Type: "string",
			Description: "Transport composition. failover is the default and needs no optional layers; mptcp (TCP aggregation) and fips (UDP overlay) are opt-in; mptcp_fips is experimental and requires fips_underlay=mptcp_udp_carrier. Missing capabilities fall back to failover/direct path.",
			Default:     "failover", Required: false, Editable: true,
			Enum: []string{"failover", "mptcp", "fips", "mptcp_fips"},
		},
		{
			Name: "FIPSUnderlay", JSONKey: "fips_underlay", Type: "string",
			Description: "How FIPS UDP is carried. routed is the baseline IP path; mptcp_udp_carrier is the explicit experimental UDP-over-bond carrier (a single UDP transport surfaced to FIPS; not standard MPTCP UDP) and is valid only with transport_mode=mptcp_fips.",
			Default:     "routed", Required: false, Editable: true,
			Enum: []string{"routed", "mptcp_udp_carrier"},
		},
		{
			Name: "FIPSScope", JSONKey: "fips_scope", Type: "string",
			Description: "Which traffic uses FIPS. control_peer_only (default) keeps guest clients on the local captive portal; client_overlay is explicit opt-in and must not expose the portal over FIPS by default.",
			Default:     "control_peer_only", Required: false, Editable: true,
			Enum: []string{"control_peer_only", "client_overlay"},
		},
		{
			Name: "MeshUnderlay", JSONKey: "mesh_underlay", Type: "string",
			Description: "Optional lab-only L2 mesh underlay. none is the default; 80211s requires transport_mode fips or mptcp_fips, sits below IP/FIPS, and never carries the captive portal on mesh L2.",
			Default:     "none", Required: false, Editable: true,
			Enum: []string{"none", "80211s"},
		},
		{
			Name: "CVMReadPolicy", JSONKey: "cvm_read_policy", Type: "string",
			Description: "ContextVM read-tool tier: public (any signed caller, default) or owner_only (maintainer npub only). Write tools and money/secret actions are always maintainer-only or excluded.",
			Default:     "public", Required: false, Editable: true,
			Enum: []string{"public", "owner_only"},
		},
		{
			Name: "BragEnabled", JSONKey: "brag_enabled", Type: "bool",
			Description: "Opt-in generic brag/wifistr publisher. Disabled by default; only coarse operator-approved aggregates and open guest-network metadata are published, never credentials, MAC/IP, exact GPS, per-user flows or secrets.",
			Default:     false, Required: false, Editable: true,
		},
		{
			Name: "BragGeohash", JSONKey: "brag_geohash", Type: "string",
			Description: "Operator-supplied coarse geohash (1-5 chars, e.g. ezjmq) required before brag or wifistr publish. No IP/geo fallback; longer/exact coordinates are refused at publish time.",
			Default:     "", Required: false, Editable: true,
		},
		{
			Name: "BragRelays", JSONKey: "brag_relays", Type: "array",
			Description: "Nostr relay URLs for optional brag events (kind 0/1/status). Empty keeps publishing disabled.",
			Default:     []string{}, Required: false, Editable: true, Children: []FieldSchema{{Type: "string"}},
		},
		{
			Name: "WifistrRelays", JSONKey: "wifistr_relays", Type: "array",
			Description: "Nostr relay URLs for kind-38787 wifistr open/captive network ads. Empty falls back to brag_relays; explicit guest SSID and coarse geohash are still required.",
			Default:     []string{}, Required: false, Editable: true, Children: []FieldSchema{{Type: "string"}},
		},
		{
			Name: "UDPCarrierEnabled", JSONKey: "udp_carrier_enabled", Type: "bool",
			Description: "Enable the experimental UDP-over-bond carrier prototype (single length-prefixed UDP transport over one TCP/MPTCP connection, surfaced to FIPS). Off by default; not standard MPTCP UDP; labgrid evidence required.",
			Default:     false, Required: false, Editable: true,
		},
		{
			Name: "UDPCarrierMode", JSONKey: "udp_carrier_mode", Type: "string",
			Description: "Carrier role: client binds the local UDP listen address and dials udp_carrier_server; server listens on udp_carrier_listen (TCP) and forwards to udp_carrier_target (UDP).",
			Default:     "client", Required: false, Editable: true,
			Enum: []string{"client", "server"},
		},
		{
			Name: "UDPCarrierListen", JSONKey: "udp_carrier_listen", Type: "string",
			Description: "Client: local UDP listen address (e.g. 127.0.0.1:51820). Server: TCP carrier listen address (e.g. :7443). Empty keeps the carrier disabled.",
			Default:     "", Required: false, Editable: true,
		},
		{
			Name: "UDPCarrierServer", JSONKey: "udp_carrier_server", Type: "string",
			Description: "Client only: TCP/MPTCP carrier endpoint host:port to dial.",
			Default:     "", Required: false, Editable: true,
		},
		{
			Name: "UDPCarrierTarget", JSONKey: "udp_carrier_target", Type: "string",
			Description: "Server only: fixed UDP peer host:port behind the carrier (stand-in for the FIPS/underlay peer).",
			Default:     "", Required: false, Editable: true,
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
				{Name: "Transport", JSONKey: "transport", Type: "string", Description: "How the bond reaches its far end: advertised-address needs peer-reachable uplink addresses; proxy-terminated is the NAT-safe shape where the client opens every path", Default: "advertised-address", Required: false, Editable: true, Enum: []string{"advertised-address", "proxy-terminated"}},
				{Name: "KeyFormat", JSONKey: "key_format", Type: "string", Description: "How the Shadowsocks credential is interpreted: password (default, classic key derivation) or base64-key (raw key used by OpenMPTCProuter's shadowsocks-libev)", Default: "password", Required: false, Editable: true, Enum: []string{"password", "base64-key"}},
				{Name: "Server", JSONKey: "server", Type: "string", Description: "Peer endpoint host:port", Default: "", Required: false, Editable: true},
				{Name: "Method", JSONKey: "method", Type: "string", Description: "Cipher suite", Default: "chacha20-ietf-poly1305", Required: false, Editable: true},
				{Name: "Password", JSONKey: "password", Type: "string", Description: "Shared secret for the bond (sensitive)", Default: "", Required: false, Editable: true, Secret: true},
				{
					Name: "Uplinks", JSONKey: "uplinks", Type: "array",
					Description: "Uplink interfaces to register as subflow endpoints", Required: false, Editable: true,
					Children: []FieldSchema{
						{Name: "Interface", JSONKey: "interface", Type: "string", Description: "Interface name", Default: "", Required: true, Editable: true},
						{Name: "Address", JSONKey: "address", Type: "string", Description: "Address to advertise (optional; learned at runtime if empty)", Required: false, Editable: true},
						{Name: "Gateway", JSONKey: "gateway", Type: "string", Description: "Uplink next hop (optional; discovered at runtime if empty; required when the uplink has no default route)", Required: false, Editable: true},
					},
				},
				{
					Name: "Tunnels", JSONKey: "tunnels", Type: "array",
					Description: "Optional per-uplink WireGuard overlays for the advertised-address shape behind NAT", Required: false, Editable: true,
					Children: []FieldSchema{
						{Name: "Name", JSONKey: "name", Type: "string", Description: "Tunnel interface name", Required: true, Editable: true},
						{Name: "Interface", JSONKey: "interface", Type: "string", Description: "Underlay uplink interface", Required: true, Editable: true},
						{Name: "LocalAddr", JSONKey: "local_addr", Type: "string", Description: "Underlay source address", Required: false, Editable: true},
						{Name: "FwMark", JSONKey: "fwmark", Type: "int", Description: "Policy-routing mark for this tunnel", Required: false, Editable: true},
						{Name: "Gateway", JSONKey: "gateway", Type: "string", Description: "Underlay next hop", Required: false, Editable: true},
						{Name: "Table", JSONKey: "table", Type: "int", Description: "Policy-routing table for this tunnel", Required: false, Editable: true},
						{Name: "PeerHost", JSONKey: "peer_host", Type: "string", Description: "Far-end host", Required: true, Editable: true},
						{Name: "PeerPort", JSONKey: "peer_port", Type: "int", Description: "Far-end port", Required: true, Editable: true, Min: 1, Max: 65535},
						{Name: "PeerPubKey", JSONKey: "peer_pubkey", Type: "string", Description: "Far-end WireGuard public key", Required: true, Editable: true},
						{Name: "Address", JSONKey: "address", Type: "string", Description: "Tunnel address advertised to the MPTCP peer", Required: true, Editable: true},
						{Name: "PrivateKey", JSONKey: "private_key", Type: "string", Description: "This side's WireGuard private key (sensitive)", Required: false, Editable: true, Secret: true},
						{Name: "Keepalive", JSONKey: "keepalive", Type: "int", Description: "Persistent keepalive in seconds", Required: false, Editable: true, Min: 0},
					},
				},
				{Name: "Subflows", JSONKey: "subflows", Type: "int", Description: "Subflow ceiling; must cover the uplink count", Default: 8, Required: false, Editable: true, Min: 1, Max: 64},
				{Name: "ReconcileIntervalSeconds", JSONKey: "reconcile_interval_s", Type: "int", Description: "Re-apply the bond on a timer to repair drift that produced no interface event. 0 disables the timer.", Default: 0, Required: false, Editable: true, Min: 0, Max: 3600},
				{Name: "SteeringCIDR", JSONKey: "steering_cidr", Type: "string", Description: "Client network whose portal-authenticated traffic is steered over the bond (the captive-portal guest network)", Default: "", Required: false, Editable: true},
				{Name: "TrustedSteeringCIDRs", JSONKey: "trusted_steering_cidrs", Type: "array", Description: "Additional non-gated client networks whose forwarded TCP is steered into the bond without an NDS portal mark (for example a managed private LAN). Never list a captive-portal guest network here: pre-auth traffic would bypass the portal.", Required: false, Editable: true, Children: []FieldSchema{{Type: "string"}}},
				{Name: "SocksPort", JSONKey: "socks_port", Type: "int", Description: "Local SOCKS port", Default: 1081, Required: false, Editable: true, Min: 1, Max: 65535},
				{Name: "TproxyPort", JSONKey: "tproxy_port", Type: "int", Description: "Transparent proxy port", Default: 1082, Required: false, Editable: true, Min: 1, Max: 65535},
				{Name: "FwMark", JSONKey: "fwmark", Type: "string", Description: "Firewall mark for policy routing", Default: "0x1", Required: false, Editable: true},
				{Name: "FwMarkTable", JSONKey: "fwmark_table", Type: "int", Description: "Routing table for marked traffic", Default: 100, Required: false, Editable: true, Min: 1, Max: 9999},
				{
					Name: "Peers", JSONKey: "peers", Type: "array",
					Description: "Candidate de-aggregation servers for rehoming. When non-empty this supersedes server/method/password; a legacy single-server config is synthesised into one peer.", Required: false, Editable: true,
					Children: []FieldSchema{
						{Name: "ID", JSONKey: "id", Type: "string", Description: "Operator-visible peer name (defaults to endpoint)", Required: false, Editable: true},
						{Name: "Endpoint", JSONKey: "endpoint", Type: "string", Description: "Peer host:port", Required: true, Editable: true},
						{Name: "Method", JSONKey: "method", Type: "string", Description: "Shadowsocks cipher", Default: "chacha20-ietf-poly1305", Required: false, Editable: true},
						{Name: "Credential", JSONKey: "credential", Type: "string", Description: "Static seed credential (the paid path returns an ephemeral per-session password instead)", Required: false, Editable: true, Secret: true},
						{Name: "Mint", JSONKey: "mint", Type: "string", Description: "Accepted Cashu mint URL", Required: false, Editable: true},
						{Name: "Metric", JSONKey: "metric", Type: "string", Description: "Price metric", Default: "bytes", Required: false, Editable: true, Enum: []string{"bytes", "milliseconds"}},
						{Name: "PricePerStep", JSONKey: "price_per_step", Type: "uint64", Description: "Price per step in sats", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "StepSize", JSONKey: "step_size", Type: "uint64", Description: "Step size in metric units", Default: uint64(0), Required: false, Editable: true, Min: uint64(0)},
						{Name: "MinSteps", JSONKey: "min_steps", Type: "uint64", Description: "Minimum steps per purchase", Default: uint64(1), Required: false, Editable: true, Min: uint64(1)},
						{Name: "PaymentEndpoint", JSONKey: "payment_endpoint", Type: "string", Description: "Cashu payment endpoint (defaults to http://<host>:2121/)", Required: false, Editable: true},
						{Name: "Priority", JSONKey: "priority", Type: "int", Description: "Operator override; higher wins before price", Default: 0, Required: false, Editable: true},
						{Name: "Transport", JSONKey: "transport", Type: "string", Description: "Transport shape for this peer", Required: false, Editable: true, Enum: []string{"advertised-address", "proxy-terminated"}},
					},
				},
				{Name: "ProbeInterval", JSONKey: "probe_interval", Type: "int", Description: "Seconds between health probes", Required: false, Editable: true, Min: 0, Max: 3600},
				{Name: "ProbeCommand", JSONKey: "probe_command", Type: "string", Description: "Optional egress probe command (exit 0 = healthy; may print JSON up/rtt_ms/loss_pct)", Required: false, Editable: true},
				{Name: "SwitchCooldown", JSONKey: "switch_cooldown", Type: "int", Description: "Seconds between discretionary switches", Required: false, Editable: true, Min: 0, Max: 86400},
				{Name: "MaxSwitchesPerHour", JSONKey: "max_switches_per_hour", Type: "int", Description: "Discretionary switch cap per hour", Required: false, Editable: true, Min: 0, Max: 60},
				{Name: "HysteresisPct", JSONKey: "hysteresis_pct", Type: "float64", Description: "A candidate must be this much cheaper/better to trigger a switch", Required: false, Editable: true, Min: 0.0, Max: 100.0},
				{Name: "FailureThreshold", JSONKey: "failure_threshold", Type: "int", Description: "Consecutive probe failures before a peer is unhealthy", Required: false, Editable: true, Min: 1, Max: 20},
				{Name: "MaxLossPct", JSONKey: "max_loss_pct", Type: "float64", Description: "Maximum acceptable packet loss percentage", Required: false, Editable: true, Min: 0.0, Max: 100.0},
				{Name: "MaxRTTMs", JSONKey: "max_rtt_ms", Type: "float64", Description: "Maximum acceptable RTT in ms (0 = no bound)", Default: 0.0, Required: false, Editable: true, Min: 0.0},
				{Name: "StatePath", JSONKey: "state_path", Type: "string", Description: "Where the active selection is published", Default: "", Required: false, Editable: true},
				{Name: "ApplyCommand", JSONKey: "apply_command", Type: "string", Description: "Optional command to start/stop the transport (credential on stdin)", Required: false, Editable: true},
				{Name: "DiscoverRelays", JSONKey: "discover_relays", Type: "array", Description: "Nostr relay URLs to discover kind-10021 capability=bonding advertisements", Required: false, Editable: true},
				{Name: "AdvertURLs", JSONKey: "advert_urls", Type: "array", Description: "Direct advert endpoints (GET returns a kind-10021 event)", Required: false, Editable: true},
				{Name: "AdvertRefresh", JSONKey: "advert_refresh", Type: "int", Description: "Seconds between direct advert refreshes", Required: false, Editable: true, Min: 0, Max: 86400},
				{Name: "MaxPeerAge", JSONKey: "max_peer_age", Type: "int", Description: "Seconds before a discovered peer expires", Required: false, Editable: true, Min: 0, Max: 604800},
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
			Name: "MaintainerNpub", JSONKey: "maintainer_npub", Type: "string",
			Description: "The maintainer's Nostr public key (bech32 npub1…). Authorizes CVM control-plane write tools and is the discovery key the maintainer dashboard subscribes to, so one npub finds every tollgate it owns. Empty = unclaimed: the router still serves customers but cannot be managed remotely and appears in no fleet view.",
			Default:     "", Required: false, Editable: true,
			// An npub1 key is 63 characters. The bound is a cheap shape gate
			// ahead of the bech32 decode so a pasted blob is refused with a
			// length message rather than a decode error.
			MaxLength: 80,
		},
	}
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
