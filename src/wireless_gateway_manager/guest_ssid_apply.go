package wireless_gateway_manager

import "fmt"

// ApplyGuestSSID writes the explicit guest-only SSID and hidden/stealth option
// to identified guest AP sections through UCI. It never writes private or
// unknown AP sections, and it commits wireless only after all guest writes
// succeed. Empty/auto-selected SSIDs are refused by PlanGuestSSID.
func (c *Connector) ApplyGuestSSID(ssid string, hidden bool) error {
	if c == nil {
		return fmt.Errorf("wireless: connector is required")
	}
	out, err := c.ExecuteUCI("show", "wireless")
	if err != nil {
		return fmt.Errorf("wireless: read wireless config: %w", err)
	}
	plans, err := PlanGuestSSID(out, ssid, hidden)
	if err != nil {
		return err
	}
	hiddenValue := "0"
	if hidden {
		hiddenValue = "1"
	}
	for _, plan := range plans {
		if _, err := c.ExecuteUCI("set", "wireless."+plan.Section+".ssid="+plan.SSID); err != nil {
			return fmt.Errorf("wireless: set guest SSID on %s: %w", plan.Section, err)
		}
		if _, err := c.ExecuteUCI("set", "wireless."+plan.Section+".ignore_broadcast_ssid="+hiddenValue); err != nil {
			return fmt.Errorf("wireless: set guest stealth on %s: %w", plan.Section, err)
		}
	}
	if _, err := c.ExecuteUCI("commit", "wireless"); err != nil {
		return fmt.Errorf("wireless: commit guest SSID: %w", err)
	}
	return nil
}
