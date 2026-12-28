package wireless_gateway_manager

import (
	"fmt"
	"strings"
	"unicode"
)

// GuestSSIDPlan is the explicit, guest-only SSID/stealth plan. It never
// selects an SSID automatically and never targets private AP sections.
type GuestSSIDPlan struct {
	Section         string `json:"section"`
	SSID            string `json:"ssid"`
	IgnoreBroadcast bool   `json:"ignore_broadcast_ssid"`
}

// ValidateExplicitGuestSSID rejects an empty/auto-selected SSID and enforces
// the 802.11 SSID byte ceiling and no control/newline characters.
func ValidateExplicitGuestSSID(ssid string) error {
	if strings.TrimSpace(ssid) == "" {
		return fmt.Errorf("guest SSID must be explicit and non-empty (no auto-selection)")
	}
	if len([]byte(ssid)) > 32 {
		return fmt.Errorf("guest SSID exceeds 32 bytes")
	}
	for _, r := range ssid {
		if unicode.IsControl(r) || r == '\r' || r == '\n' {
			return fmt.Errorf("guest SSID contains control characters")
		}
	}
	return nil
}

// PlanGuestSSID maps the explicit guest SSID/hidden choice only onto identified
// guest AP sections from UCI. Private sections are excluded by guestAPPolicy and
// are never returned. It performs no I/O and mutates no router state.
func PlanGuestSSID(wirelessUCI string, ssid string, hidden bool) ([]GuestSSIDPlan, error) {
	if err := ValidateExplicitGuestSSID(ssid); err != nil {
		return nil, err
	}
	sections := parseWirelessSections(wirelessUCI)
	_, guestSections, _ := guestAPPolicy(sections)
	if len(guestSections) == 0 {
		return nil, fmt.Errorf("no guest AP sections identified; refusing to plan private/unknown AP changes")
	}
	plans := make([]GuestSSIDPlan, 0, len(guestSections))
	for section := range guestSections {
		plans = append(plans, GuestSSIDPlan{Section: section, SSID: ssid, IgnoreBroadcast: hidden})
	}
	return plans, nil
}
