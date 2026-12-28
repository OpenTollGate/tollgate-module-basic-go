package cli

import (
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/wireless_gateway_manager"
)

// CLIMessage represents communication between CLI client and service
type CLIMessage struct {
	Command   string            `json:"command"`
	Args      []string          `json:"args,omitempty"`
	Flags     map[string]string `json:"flags,omitempty"`
	Timestamp time.Time         `json:"timestamp"`
}

// CLIResponse represents a response from the service
type CLIResponse struct {
	Success   bool        `json:"success"`
	Message   string      `json:"message,omitempty"`
	Data      interface{} `json:"data,omitempty"`
	Error     string      `json:"error,omitempty"`
	Progress  string      `json:"progress,omitempty"`
	Timestamp time.Time   `json:"timestamp"`
}

// WalletInfo represents wallet information
type WalletInfo struct {
	Balance     uint64 `json:"balance_sats"`
	Address     string `json:"address,omitempty"`
	DrainTarget string `json:"drain_target,omitempty"`
}

// CashuToken represents a Cashu token for a specific mint
type CashuToken struct {
	MintURL string `json:"mint_url"`
	Balance uint64 `json:"balance_sats"`
	Token   string `json:"token"`
}

// MintDrainError describes the failure of draining a single mint within a
// multi-mint wallet drain.
type MintDrainError struct {
	MintURL string `json:"mint_url"`
	Error   string `json:"error"`
}

// WalletDrainResult represents the result of draining a wallet. A drain is
// not atomic across mints: Success is false if any mint failed, Partial is
// true when at least one other mint's token was produced, and Tokens always
// contains every successfully produced token — a per-mint failure must
// never discard them (issue #375).
type WalletDrainResult struct {
	Success bool             `json:"success"`
	Partial bool             `json:"partial"`
	Tokens  []CashuToken     `json:"tokens"`
	Errors  []MintDrainError `json:"errors,omitempty"`
	Total   uint64           `json:"total_sats"`
}

// ServiceStatus represents basic service status
type ServiceStatus struct {
	Running   bool   `json:"running"`
	Version   string `json:"version"`
	Uptime    string `json:"uptime"`
	ConfigOK  bool   `json:"config_ok"`
	WalletOK  bool   `json:"wallet_ok"`
	NetworkOK bool   `json:"network_ok"`
	// WalletDegraded/Reason distinguish "wallet up" from "merchant present
	// but degraded" — WalletOK alone reads true for a degraded merchant.
	// Reason carries the classified cause (storage-mmap vs no reachable
	// mints) so the board can show the operator the real story (#824).
	WalletDegraded bool   `json:"wallet_degraded"`
	WalletReason   string `json:"wallet_reason"`
}

// UpdateStatus is the update block carried by the `version` command. It is a
// read-only report: nothing here installs, restarts or reloads anything.
//
// The fields are deliberately flat and always present so an rpcd JSON bridge
// can map them one-to-one onto a board card without inferring meaning from a
// missing key. `error` is set when the last check failed, and `comparable` is
// false whenever either side of the comparison is not a release marker — in
// which case `update_available` must never be rendered as "up to date".
type UpdateStatus struct {
	Current         string `json:"current"`
	Latest          string `json:"latest"`
	UpdateAvailable bool   `json:"update_available"`
	Comparable      bool   `json:"comparable"`
	Channel         string `json:"channel"`
	CheckedAt       string `json:"checked_at"`
	Error           string `json:"error,omitempty"`
}

// PrivateNetworkInfo represents private network configuration
type PrivateNetworkInfo struct {
	SSID     string `json:"ssid"`
	Password string `json:"password"`
	Enabled  bool   `json:"enabled"`
}

type UpstreamNetwork struct {
	SSID                   string `json:"ssid"`
	Signal                 int    `json:"signal"`
	Channel                string `json:"channel"`
	Encryption             string `json:"encryption"`
	BSSID                  string `json:"bssid"`
	Radio                  string `json:"radio"`
	Band                   string `json:"band"` // "2g"/"5g", or "unknown"
	IsTollGate             bool   `json:"is_tollgate"`
	AdvertisedPricePerStep int    `json:"price_per_step,omitempty"` // scan-side hint; not authoritative
	AdvertisedStepSize     int    `json:"step_size,omitempty"`
	IsReseller             bool   `json:"is_reseller,omitempty"`
	HasInternet            bool   `json:"has_internet,omitempty"`
	OpenNetwork            bool   `json:"open_network,omitempty"`
	MintURL                string `json:"mint_url,omitempty"`
	Pubkey                 string `json:"pubkey,omitempty"` // hex-encoded signed advertisement key
	// FirmwareRisk is the advisory hint for this AP's vendor prefix, if the
	// shipped table knows it. Nil for TollGate peers and unknown vendors.
	FirmwareRisk *wireless_gateway_manager.FirmwareRisk `json:"firmware_risk,omitempty"`
}

type UpstreamSTA struct {
	CanReconnect bool   `json:"can_reconnect"`
	SSID         string `json:"ssid"`
	Status       string `json:"status"`
	Radio        string `json:"radio"`
	Encryption   string `json:"encryption"`
}
