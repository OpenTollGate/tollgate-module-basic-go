// Package capability_registry is the single enumerable list of safe admin
// capabilities exposed over ContextVM (and advertised to schema-driven
// portal/napplet clients). Money and secret operations are deliberately
// excluded: there is no config flag that adds them back.
package capability_registry

import (
	"fmt"
	"strings"
)

const (
	ReadPublic = "public" // any signed caller
	ReadOwner  = "owner"  // maintainer only
)

// Tool is one capability. CLICommand/CLIArgs map it onto the local TollGate
// CLI socket; ArgNames names the MCP tool arguments appended after CLIArgs.
type Tool struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	CLICommand  string   `json:"cli_command"`
	CLIArgs     []string `json:"cli_args,omitempty"`
	ArgNames    []string `json:"arg_names,omitempty"`
	Write       bool     `json:"write"`
	ReadTier    string   `json:"read_tier"`
}

// Excluded documents commands that must never become tools. Their responses
// carry spendable ecash or secret material, or they execute outside the socket
// server.
var Excluded = []string{
	"wallet drain (spendable ecash in response)",
	"wallet fund (pushes a token through a relay)",
	"ssl * (credential material)",
	"identity reveal-seed / wallet seed (key material)",
	"logs / service start-stop-restart (local-only, not socket commands)",
}

// ToolSurface returns the complete enumerable surface. Order is stable so the
// kind-11317 announcement and tools/list do not churn between runs.
func ToolSurface() []Tool {
	return []Tool{
		// read tools; public to signed callers unless cvm_read_policy=owner_only
		{Name: "status", Description: "Service status: uptime, running state, config/wallet/network health", CLICommand: "status", ReadTier: ReadPublic},
		{Name: "health", Description: "Liveness probe: returns healthy only when components are up", CLICommand: "health", ReadTier: ReadPublic},
		{Name: "version", Description: "Version, commit and build info of the running service", CLICommand: "version", ReadTier: ReadPublic},
		{Name: "wallet_balance", Description: "Wallet balance in sats (no secrets)", CLICommand: "wallet", CLIArgs: []string{"balance"}, ReadTier: ReadPublic},
		{Name: "wallet_info", Description: "Wallet info: balance and addresses (no key material)", CLICommand: "wallet", CLIArgs: []string{"info"}, ReadTier: ReadPublic},
		{Name: "config_get", Description: "Current configuration (secrets redacted by the service)", CLICommand: "config", CLIArgs: []string{"get"}, ReadTier: ReadPublic},
		{Name: "config_schema", Description: "Configuration schema: every field, its type and editability", CLICommand: "config", CLIArgs: []string{"schema"}, ReadTier: ReadPublic},
		{Name: "private_status", Description: "Private network state: SSID, enabled", CLICommand: "network", CLIArgs: []string{"private", "status"}, ReadTier: ReadPublic},
		{Name: "upstream_list", Description: "Configured upstream STA interfaces", CLICommand: "upstream", CLIArgs: []string{"list-upstream"}, ReadTier: ReadPublic},
		{Name: "upstream_known", Description: "Known upstream networks from the last scan", CLICommand: "upstream", CLIArgs: []string{"known"}, ReadTier: ReadPublic},
		{Name: "upstream_scan", Description: "Scan for upstream WiFi networks now (read-only; does not connect)", CLICommand: "upstream", CLIArgs: []string{"scan"}, ReadTier: ReadPublic},
		{Name: "transport_status", Description: "Selected transport mode, feasibility, layers, warnings and safe fallback", CLICommand: "network", CLIArgs: []string{"transport", "status"}, ReadTier: ReadPublic},
		{Name: "stealth_status", Description: "Stealth SSID mode and explicit guest_ssid selection (never writes)", CLICommand: "network", CLIArgs: []string{"stealth", "status"}, ReadTier: ReadPublic},
		{Name: "stealth_suggestions", Description: "Offline blend-in SSID suggestions (suggestion-only; never writes config)", CLICommand: "network", CLIArgs: []string{"stealth", "suggest"}, ReadTier: ReadPublic},
		{Name: "publish_status", Description: "Opt-in brag/wifistr publishing status (enabled, coarse geohash, relay counts; no secrets)", CLICommand: "publish", CLIArgs: []string{"status"}, ReadTier: ReadPublic},

		// write tools; maintainer only
		{Name: "config_set", Description: "Set one config key; validated by the same rules as `tollgate config set`", CLICommand: "config", CLIArgs: []string{"set"}, ArgNames: []string{"key", "value"}, Write: true, ReadTier: ReadOwner},
		{Name: "private_enable", Description: "Enable the private network", CLICommand: "network", CLIArgs: []string{"private", "enable"}, Write: true, ReadTier: ReadOwner},
		{Name: "private_disable", Description: "Disable the private network", CLICommand: "network", CLIArgs: []string{"private", "disable"}, Write: true, ReadTier: ReadOwner},
		{Name: "private_rename", Description: "Rename the private network (arg: new SSID)", CLICommand: "network", CLIArgs: []string{"private", "rename"}, ArgNames: []string{"ssid"}, Write: true, ReadTier: ReadOwner},
		{Name: "stealth_apply", Description: "Explicitly choose the guest SSID and apply it (arg: ssid). Suggestions are never applied automatically", CLICommand: "network", CLIArgs: []string{"stealth", "apply"}, ArgNames: []string{"ssid"}, Write: true, ReadTier: ReadOwner},
		{Name: "publish_milestone", Description: "Publish a rate-limited kind-1 aggregate milestone (arg: summary; no user/topology data; opt-in/geohash required)", CLICommand: "publish", CLIArgs: []string{"milestone"}, ArgNames: []string{"summary"}, Write: true, ReadTier: ReadOwner},
		{Name: "publish_wifistr", Description: "Publish the operator's open guest network as kind-38787 (arg: ssid; security None, no credentials, coarse geohash required)", CLICommand: "publish", CLIArgs: []string{"wifistr"}, ArgNames: []string{"ssid"}, Write: true, ReadTier: ReadOwner},
	}
}

// ByName looks up one tool.
func ByName(name string) (Tool, bool) {
	for _, t := range ToolSurface() {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// ValidateSurface guards invariants the security boundary relies on. It is
// called by tests and can be used by a daemon at startup.
func ValidateSurface(tools []Tool) error {
	seen := map[string]bool{}
	for _, t := range tools {
		if t.Name == "" || t.CLICommand == "" {
			return fmt.Errorf("tool with empty name or CLI command: %+v", t)
		}
		if seen[t.Name] {
			return fmt.Errorf("duplicate tool name %q", t.Name)
		}
		seen[t.Name] = true
		if t.Write && t.ReadTier != ReadOwner {
			return fmt.Errorf("write tool %q must be owner-tier", t.Name)
		}
		if t.ReadTier != ReadPublic && t.ReadTier != ReadOwner {
			return fmt.Errorf("tool %q has invalid read tier %q", t.Name, t.ReadTier)
		}
		lower := strings.ToLower(t.Name + " " + t.CLICommand + " " + strings.Join(t.CLIArgs, " "))
		for _, banned := range []string{"drain", "fund", "ssl", "seed", "reveal-seed"} {
			if strings.Contains(lower, banned) {
				return fmt.Errorf("tool %q exposes excluded capability %q", t.Name, banned)
			}
		}
	}
	return nil
}
