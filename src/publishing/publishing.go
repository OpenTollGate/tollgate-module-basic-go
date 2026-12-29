// Package publishing builds the optional, disabled-by-default coarse aggregate
// publication payload. It performs no network I/O; a caller must separately
// schedule and send payloads only after explicit operator enablement.
package publishing

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

var (
	ErrDisabled = errors.New("publishing: disabled")
	ErrEndpoint = errors.New("publishing: enabled publishing requires an https endpoint")
)

// Aggregate is the complete allowed coarse dataset. There are deliberately no
// fields for location, SSIDs, MACs, per-user traffic, credentials, peer lists,
// or network topology.
type Aggregate struct {
	RouterCount    int    `json:"router_count"`
	ActiveSessions int    `json:"active_sessions"`
	BytesServed    uint64 `json:"bytes_served"`
}

type Payload struct {
	Version        int    `json:"version"`
	RouterCount    int    `json:"router_count"`
	ActiveSessions int    `json:"active_sessions"`
	BytesServed    uint64 `json:"bytes_served"`
}

// BuildPayload refuses disabled or incomplete config and returns only the
// coarse aggregate whitelist.
func BuildPayload(cfg config_manager.PublishingConfig, agg Aggregate) ([]byte, error) {
	if !cfg.Enabled {
		return nil, ErrDisabled
	}
	if cfg.IntervalSeconds < 60 || cfg.IntervalSeconds > 86400 {
		return nil, fmt.Errorf("publishing: interval_seconds must be 60..86400")
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, ErrEndpoint
	}
	if agg.RouterCount < 0 || agg.ActiveSessions < 0 {
		return nil, fmt.Errorf("publishing: aggregate values must be non-negative")
	}
	return json.Marshal(Payload{
		Version:        1,
		RouterCount:    agg.RouterCount,
		ActiveSessions: agg.ActiveSessions,
		BytesServed:    agg.BytesServed,
	})
}
