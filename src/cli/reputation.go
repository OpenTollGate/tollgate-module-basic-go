package cli

import (
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation"
)

// UpstreamReputation is the serialisable view of one upstream's local history.
type UpstreamReputation struct {
	Pubkey          string    `json:"pubkey"`
	GatewayIP       string    `json:"gateway_ip,omitempty"`
	State           string    `json:"state"`
	KnownSince      time.Time `json:"known_since"`
	LastSeen        time.Time `json:"last_seen"`
	Sessions        int       `json:"sessions"`
	Reached         int       `json:"reached"`
	LastSessionAt   time.Time `json:"last_session_at,omitempty"`
	PaidSats        uint64    `json:"paid_sats,omitempty"`
	UnservedSeconds uint64    `json:"unserved_seconds,omitempty"`
}

// handleUpstreamReputation lists the upstreams this router has history for,
// with the local verdict (worked / avoid / nothing). Reports and certificates
// are a separate, warn-only layer; this view is the router's own experience.
func (s *CLIServer) handleUpstreamReputation(flags map[string]string) CLIResponse {
	if s.reputation == nil {
		return CLIResponse{
			Success:   false,
			Error:     "upstream reputation history is not available",
			Timestamp: time.Now(),
		}
	}
	now := time.Now().UTC()
	list := s.reputation.List()
	result := make([]UpstreamReputation, 0, len(list))
	for i := range list {
		u := &list[i]
		view := UpstreamReputation{
			Pubkey:     u.Pubkey,
			GatewayIP:  u.GatewayIP,
			State:      string(reputation.Judge(u, now)),
			KnownSince: u.KnownSince,
			LastSeen:   u.LastSeen,
			Sessions:   len(u.Sessions),
		}
		for _, session := range u.Sessions {
			if session.Reached {
				view.Reached++
			}
			if session.Start.After(view.LastSessionAt) {
				view.LastSessionAt = session.Start
			}
			view.PaidSats += session.PaidSats
		}
		for _, pkg := range u.Packages {
			view.UnservedSeconds += pkg.UnservedSeconds
		}
		result = append(result, view)
	}
	return CLIResponse{
		Success:   true,
		Message:   "local upstream reputation (this router's own sessions)",
		Data:      result,
		Timestamp: now,
	}
}
