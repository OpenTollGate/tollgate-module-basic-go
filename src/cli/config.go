package cli

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func (s *CLIServer) handleConfigCommand(args []string, flags map[string]string) CLIResponse {
	if len(args) == 0 {
		return CLIResponse{
			Success:   false,
			Error:     "Config command requires a subcommand (get, set, set-owner-lightning, apply, schema, transport-status, save, save-identities)",
			Timestamp: time.Now(),
		}
	}

	subcommand := args[0]
	switch subcommand {
	case "get":
		return s.handleConfigGet()
	case "set":
		if len(args) < 3 {
			return CLIResponse{
				Success:   false,
				Error:     "config set requires <key> <value>",
				Timestamp: time.Now(),
			}
		}
		return s.handleConfigSet(args[1], args[2])
	case "set-owner-lightning":
		if len(args) < 2 {
			return CLIResponse{
				Success: false, Error: "config set-owner-lightning requires <lightning-address>", Timestamp: time.Now(),
			}
		}
		return s.handleOwnerLightningSet(args[1])
	case "apply":
		return s.handleConfigApply()
	case "schema":
		return s.handleConfigSchema()
	case "transport-status":
		return s.handleTransportStatus()
	case "save":
		if len(args) < 2 {
			return CLIResponse{
				Success:   false,
				Error:     "config save requires <json-string>",
				Timestamp: time.Now(),
			}
		}
		return s.handleConfigSave(args[1])
	case "save-identities":
		if len(args) < 2 {
			return CLIResponse{
				Success:   false,
				Error:     "config save-identities requires <json-string>",
				Timestamp: time.Now(),
			}
		}
		return s.handleIdentitiesSave(args[1])
	default:
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Unknown config subcommand: %s (supported: get, set, set-owner-lightning, apply, schema, transport-status, save, save-identities)", subcommand),
			Timestamp: time.Now(),
		}
	}
}

// handleConfigGet returns the whole configuration. Schema fields marked
// `secret` are blanked and their state is reported separately: this payload is
// rendered by the board's Settings page and merged back into a wholesale
// `config save`, so it must never carry the private network's passphrase —
// nor the identities' Nostr private keys, which sign payouts and
// advertisements and are strictly more damaging than the passphrase (#635).
func (s *CLIServer) handleConfigGet() CLIResponse {
	if s.configManager == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Config manager not available",
			Timestamp: time.Now(),
		}
	}

	cfg := s.configManager.GetConfig()
	identities := s.configManager.GetIdentities()

	secretSet := secretFieldState(cfg)
	for _, marker := range identitySecretState(identities) {
		secretSet[marker] = true
	}

	return CLIResponse{
		Success: true,
		Message: "Configuration retrieved",
		Data: map[string]interface{}{
			"config":              redactSecretFields(cfg),
			"identities":          redactIdentitySecrets(identities),
			"secret_set":          secretSet,
			"owner_lightning_set": identities.OwnerLightningSet(),
		},
		Timestamp: time.Now(),
	}
}

// handleOwnerLightningSet creates or updates the public owner identity without
// requiring an operator or UI to rewrite unrelated identities (including the
// merchant signing key). Only user@host addresses are supported by src/lightning;
// syntax is checked locally, while service availability requires an invoice probe.
func (s *CLIServer) handleOwnerLightningSet(address string) CLIResponse {
	if s.configManager == nil {
		return CLIResponse{Success: false, Error: "Config manager not available", Timestamp: time.Now()}
	}
	address = strings.TrimSpace(address)
	if err := validateOwnerLightningAddress(address); err != nil {
		return CLIResponse{Success: false, Error: err.Error(), Timestamp: time.Now()}
	}
	identities := s.configManager.GetIdentities()
	if identities == nil {
		return CLIResponse{Success: false, Error: "Identities configuration is not available", Timestamp: time.Now()}
	}
	found := false
	for i := range identities.PublicIdentities {
		if identities.PublicIdentities[i].Name == "owner" {
			identities.PublicIdentities[i].LightningAddress = address
			found = true
			break
		}
	}
	if !found {
		identities.PublicIdentities = append(identities.PublicIdentities, config_manager.PublicIdentity{
			Name: "owner", LightningAddress: address,
		})
	}
	if err := config_manager.SaveIdentities(s.configManager.IdentitiesFilePath, identities); err != nil {
		return CLIResponse{Success: false, Error: fmt.Sprintf("Failed to save owner Lightning address: %v", err), Timestamp: time.Now()}
	}
	if err := s.configManager.ReloadIdentities(); err != nil {
		return CLIResponse{Success: false, Error: fmt.Sprintf("Owner Lightning address saved but reload failed: %v", err), Timestamp: time.Now()}
	}
	return CLIResponse{Success: true, Message: "Owner Lightning address saved", Timestamp: time.Now()}
}

// validateOwnerLightningAddress mirrors the user@host input consumed by
// GetInvoiceFromLightningAddress, which interpolates both parts into an HTTPS
// URL. Reject URL delimiters rather than letting them change that request's
// authority, path or query. This deliberately does not resolve DNS or fetch an
// invoice, and does not claim that a syntactically valid destination is payable.
func validateOwnerLightningAddress(address string) error {
	invalid := fmt.Errorf("owner Lightning address must use user@host format (LNURLs and invoices are not supported)")
	if strings.ContainsFunc(address, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return invalid
	}
	parts := strings.Split(address, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.ContainsAny(parts[0], "/\\?#%:") {
		return invalid
	}
	u, err := url.Parse("https://" + parts[1])
	if err != nil || u.Host != parts[1] || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(parts[1], "/\\?#%") {
		return invalid
	}
	host := u.Hostname()
	if host == "" {
		return invalid
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return invalid
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return invalid
	}
	if net.ParseIP(host) == nil {
		if strings.ContainsAny(u.Host, "[]") || len(host) > 253 {
			return invalid
		}
		for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return invalid
			}
			for _, r := range label {
				if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
					return invalid
				}
			}
		}
	}
	return nil
}

// TransportCapabilities reports the runtime evidence the transport status
// calculator needs. It is intentionally an injectable seam: PR 1 adds no
// probes or mutations, while later runtime PRs can supply real evidence.
type TransportCapabilities interface {
	TransportCapabilities() config_manager.TransportCapabilities
}

// handleConfigApply converges every declared operator setting onto this router
// on demand. The same work runs automatically after a config write and at
// daemon start; this is the explicit "make the router match the file" verb,
// for a hand-edited config.json.
func (s *CLIServer) handleConfigApply() CLIResponse {
	if s.configManager == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Config manager not available",
			Timestamp: time.Now(),
		}
	}

	results := ApplyOperatorSettings(s.configManager.GetConfig())

	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("Operator settings converged (%s)", applySummary(results)),
		Data:      map[string]interface{}{"applied": results},
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleConfigSet(key, value string) CLIResponse {
	if s.configManager == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Config manager not available",
			Timestamp: time.Now(),
		}
	}

	err := config_manager.SetDotPath(s.configManager, key, value)
	if err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to set %s: %v", key, err),
			Timestamp: time.Now(),
		}
	}

	// A declared setting is worth nothing until the component that enforces it
	// has it: converge the runtime now (UCI wireless for the private-network
	// credentials, the generated admin-scope fragment for admin_access) and
	// report per setting what happened. Compare-and-converge, so a key that maps
	// to no applier costs one comparison and changes nothing.
	results := ApplyOperatorSettings(s.configManager.GetConfig())

	// vendor_ie_discovery is read once when the scanner is constructed. Apply
	// it live here so the Peering page's "Discover TollGate peers" toggle
	// takes effect without a daemon restart.
	if key == "upstream_wifi.vendor_ie_discovery" {
		if setter, ok := s.scanner.(interface{ SetVendorIEDiscovery(bool) }); ok {
			if cfg := s.configManager.GetConfig(); cfg != nil {
				setter.SetVendorIEDiscovery(cfg.UpstreamWifi.VendorIEDiscovery)
			}
		}
	}

	data := map[string]interface{}{
		"key":     key,
		"applied": results,
	}

	message := ""
	if isSecretJSONKey(key) {
		// A secret is never echoed back: the response is rendered by the board
		// and kept by whatever shell ran the command.
		message = fmt.Sprintf("Set %s (value withheld)", key)
	} else {
		message = fmt.Sprintf("Set %s = %s (restart tollgate-wrt to apply)", key, value)
		data["value"] = value
	}

	return CLIResponse{
		Success:   true,
		Message:   fmt.Sprintf("%s; %s", message, applySummary(results)),
		Data:      data,
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleTransportStatus() CLIResponse {
	if s.configManager == nil || s.configManager.GetConfig() == nil {
		return CLIResponse{Success: false, Error: "Config manager not available", Timestamp: time.Now()}
	}
	// Absent probe evidence is deliberately all-false: optional transport
	// modes remain fail-closed rather than being inferred from config alone.
	capabilities := config_manager.DirectFIPSCapabilities()
	if provider, ok := s.scanner.(TransportCapabilities); ok {
		capabilities = provider.TransportCapabilities()
	}
	status := config_manager.ComputeTransportStatus(*s.configManager.GetConfig(), capabilities)
	return CLIResponse{Success: true, Message: "Transport status", Data: status, Timestamp: time.Now()}
}

func (s *CLIServer) handleConfigSchema() CLIResponse {
	return CLIResponse{
		Success: true,
		Message: "Configuration schema",
		Data: map[string]interface{}{
			"config":     config_manager.GetConfigSchema(),
			"identities": config_manager.GetIdentitiesSchema(),
		},
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleConfigSave(jsonStr string) CLIResponse {
	if s.configManager == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Config manager not available",
			Timestamp: time.Now(),
		}
	}

	var cfg config_manager.Config
	if err := json.Unmarshal([]byte(jsonStr), &cfg); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Invalid JSON: %v", err),
			Timestamp: time.Now(),
		}
	}

	requiredFields := []string{"config_version", "metric", "step_size", "accepted_mints", "profit_share"}
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(jsonStr), &raw); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("JSON parse error: %v", err),
			Timestamp: time.Now(),
		}
	}
	var missing []string
	for _, f := range requiredFields {
		if _, ok := raw[f]; !ok {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Missing required fields: %v", missing),
			Timestamp: time.Now(),
		}
	}

	if err := cfg.ValidateProfitShare(); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Invalid profit_share: %v", err),
			Timestamp: time.Now(),
		}
	}

	// A wholesale save replaces the whole file, so it is the one path that can
	// silently erase a setting: `config get` blanks secret fields (see
	// redactSecretFields), and the board merges that payload back here. An empty
	// incoming value therefore means "unchanged", never "clear", for every
	// operator setting whose empty value is already "keep what the router has".
	preserved := []string{}
	if stored := s.configManager.GetConfig(); stored != nil {
		if cfg.PrivateKey == "" && stored.PrivateKey != "" {
			cfg.PrivateKey = stored.PrivateKey
			preserved = append(preserved, "private_key")
		}
		if cfg.PrivateSSID == "" && stored.PrivateSSID != "" {
			cfg.PrivateSSID = stored.PrivateSSID
			preserved = append(preserved, "private_ssid")
		}
		if cfg.PrivateEncryption == "" && stored.PrivateEncryption != "" {
			cfg.PrivateEncryption = stored.PrivateEncryption
			preserved = append(preserved, "private_encryption")
		}
		if cfg.AdminAccess == "" && stored.AdminAccess != "" {
			cfg.AdminAccess = stored.AdminAccess
			preserved = append(preserved, "admin_access")
		}
		if cfg.MPTCPBonding.Password == "" && stored.MPTCPBonding.Password != "" {
			cfg.MPTCPBonding.Password = stored.MPTCPBonding.Password
			preserved = append(preserved, "mptcp_bonding.password")
		}
		if cfg.Mining.PoolPassword == "" && stored.Mining.PoolPassword != "" {
			cfg.Mining.PoolPassword = stored.Mining.PoolPassword
			preserved = append(preserved, "mining.pool_password")
		}
	}

	// The wholesale path bypasses per-key schema validation, so the enum values
	// a wrong string can break the router with are checked here: an unknown
	// private_encryption would take the private network down, and an unknown
	// admin_access must not silently become the default scope.
	if err := config_manager.ValidateValue("private_encryption", cfg.PrivateEncryption); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Invalid private_encryption: %v", err),
			Timestamp: time.Now(),
		}
	}
	if err := config_manager.ValidateValue("admin_access", cfg.AdminAccess); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Invalid admin_access: %v", err),
			Timestamp: time.Now(),
		}
	}
	if cfg.Mining.Backend != "" {
		if err := config_manager.ValidateValue("mining.backend", cfg.Mining.Backend); err != nil {
			return CLIResponse{
				Success:   false,
				Error:     fmt.Sprintf("Invalid mining.backend: %v", err),
				Timestamp: time.Now(),
			}
		}
	}
	if cfg.Mining.ListenPort != 0 && (cfg.Mining.ListenPort < 1 || cfg.Mining.ListenPort > 65535) {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Invalid mining.listen_port: %d out of range 1..65535", cfg.Mining.ListenPort),
			Timestamp: time.Now(),
		}
	}
	if err := config_manager.ValidateNetworkIntent(cfg); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Invalid network configuration: %v", err),
			Timestamp: time.Now(),
		}
	}

	if err := config_manager.SaveConfig(s.configManager.ConfigFilePath, &cfg); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to save config: %v", err),
			Timestamp: time.Now(),
		}
	}

	if err := s.configManager.ReloadConfig(); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Config saved but reload failed: %v", err),
			Timestamp: time.Now(),
		}
	}

	results := ApplyOperatorSettings(s.configManager.GetConfig())

	message := fmt.Sprintf("Configuration saved; %s", applySummary(results))
	if len(preserved) > 0 {
		message = fmt.Sprintf("%s (kept unchanged: %s)", message, strings.Join(preserved, ", "))
	}

	return CLIResponse{
		Success:   true,
		Message:   message,
		Data:      map[string]interface{}{"applied": results},
		Timestamp: time.Now(),
	}
}

func (s *CLIServer) handleIdentitiesSave(jsonStr string) CLIResponse {
	if s.configManager == nil {
		return CLIResponse{
			Success:   false,
			Error:     "Config manager not available",
			Timestamp: time.Now(),
		}
	}

	var identities config_manager.IdentitiesConfig
	if err := json.Unmarshal([]byte(jsonStr), &identities); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Invalid JSON: %v", err),
			Timestamp: time.Now(),
		}
	}

	// Preserve-on-save for identity secrets (#635): `config get` hands out
	// owned identities with blanked private keys, and a board that merges
	// that payload and sends it back here must not wipe the stored keys. An
	// incoming empty key for a known name keeps the stored one; an incoming
	// key (new identity, or an intentional rotation) is taken as given.
	stored := s.configManager.GetIdentities()
	storedKeys := make(map[string]string, len(stored.OwnedIdentities))
	for _, owned := range stored.OwnedIdentities {
		storedKeys[owned.Name] = owned.PrivateKey
	}
	for i := range identities.OwnedIdentities {
		if identities.OwnedIdentities[i].PrivateKey == "" {
			identities.OwnedIdentities[i].PrivateKey = storedKeys[identities.OwnedIdentities[i].Name]
		}
	}

	if err := config_manager.SaveIdentities(s.configManager.IdentitiesFilePath, &identities); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Failed to save identities: %v", err),
			Timestamp: time.Now(),
		}
	}

	if err := s.configManager.ReloadIdentities(); err != nil {
		return CLIResponse{
			Success:   false,
			Error:     fmt.Sprintf("Identities saved but reload failed: %v", err),
			Timestamp: time.Now(),
		}
	}

	return CLIResponse{
		Success:   true,
		Message:   "Identities saved (restart tollgate-wrt to apply)",
		Timestamp: time.Now(),
	}
}

// isSecretJSONKey reports whether a dotpath names a schema field marked secret,
// so a response can withhold the value it was handed instead of echoing it.
func isSecretJSONKey(key string) bool {
	for _, secret := range secretJSONKeys() {
		if key == secret || strings.HasPrefix(key, secret+".") {
			return true
		}
	}
	return false
}
