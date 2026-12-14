package cli

import (
	"context"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
)

// UpstreamReputation is the serialisable view of one upstream's local history
// and, when a relay source is given, the published reports about it.
type UpstreamReputation struct {
	Pubkey          string         `json:"pubkey"`
	GatewayIP       string         `json:"gateway_ip,omitempty"`
	State           string         `json:"state"`
	KnownSince      time.Time      `json:"known_since"`
	LastSeen        time.Time      `json:"last_seen"`
	Sessions        int            `json:"sessions"`
	Reached         int            `json:"reached"`
	LastSessionAt   time.Time      `json:"last_session_at,omitempty"`
	PaidSats        uint64         `json:"paid_sats,omitempty"`
	UnservedSeconds uint64         `json:"unserved_seconds,omitempty"`
	Reports         int            `json:"reports,omitempty"`
	ReportSat       uint64         `json:"report_sat,omitempty"`
	Problems        map[string]int `json:"problems,omitempty"`
	ReportError     string         `json:"report_error,omitempty"`
	Age             *exitproto.Age `json:"age,omitempty"`
}

// handleUpstreamReputation lists the upstreams this router has history for,
// with the local verdict (worked / avoid / nothing). With --relays (or an
// injected source) it also shows the published reports about each upstream;
// those warn, they never change the state.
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

	source := s.reputationSource
	if source == nil {
		if raw := strings.TrimSpace(flags["relays"]); raw != "" {
			var relays []exitproto.Querier
			for _, url := range strings.Split(raw, ",") {
				if url = strings.TrimSpace(url); url != "" {
					relays = append(relays, exitproto.Relay{URL: url, Timeout: exitproto.DefaultTimeout})
				}
			}
			if len(relays) == 0 {
				return CLIResponse{Success: false, Error: "--relays named no usable relay", Timestamp: now}
			}
			source = exitproto.RelaySource{Relays: relays, Timeout: 2 * exitproto.DefaultTimeout}
		}
	}
	if source != nil {
		reader := exitproto.Reader{Source: source}
		if flags["age"] == "true" {
			reader.Headers = exitproto.Explorer{}
		}
		for i := range result {
			if result[i].Pubkey == "" {
				continue
			}
			if i >= 20 {
				break
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			rep, err := reader.ReadExit(ctx, result[i].Pubkey, uint64(now.Unix()))
			cancel()
			if err != nil {
				result[i].ReportError = err.Error()
				continue
			}
			result[i].Reports = rep.Summary.Count
			result[i].ReportSat = rep.Summary.Sat
			if len(rep.Summary.ByProblem) > 0 {
				result[i].Problems = make(map[string]int, len(rep.Summary.ByProblem))
				for problem, count := range rep.Summary.ByProblem {
					result[i].Problems[string(problem)] = count
				}
			}
			result[i].Age = rep.Age
		}
	}

	return CLIResponse{
		Success:   true,
		Message:   "local upstream reputation (this router's own sessions; published reports warn and never decide the state)",
		Data:      result,
		Timestamp: now,
	}
}
