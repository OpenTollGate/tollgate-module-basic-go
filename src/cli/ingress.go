package cli

import (
	"time"
)

// IngressStatusProvider is the seam the daemon uses to hand the router's
// public-reachability view to the CLI server, modelled exactly on
// UpdateStatusProvider. It is optional: a CLI-only build answers that no
// provider is wired, and that must be reported as "not checked", never as
// reachable.
//
// The interface speaks in IngressStatus (a plain struct declared in types.go)
// rather than in the ingresscheck package's type, because ingresscheck is a
// sibling package the root module may not want the CLI module to depend on
// directly — the same reason UpdateStatusProvider exists in this shape. The
// adapter that maps ingresscheck.Status onto IngressStatus lives on the daemon
// side.
type IngressStatusProvider interface {
	// IngressStatus returns the current classification without measuring
	// anything: the daemon owns when the observation is refreshed.
	IngressStatus() IngressStatus
}

// SetIngressStatusProvider wires the live ingress view used by the admin board
// and `tollgate ingress status`.
func (s *CLIServer) SetIngressStatusProvider(p IngressStatusProvider) {
	s.ingressProvider = p
}

// ingressStatus returns the ingress block, or a "not available in this build"
// block when no provider is wired.
func (s *CLIServer) ingressStatus() IngressStatus {
	if s.ingressProvider == nil {
		return IngressStatus{
			State:  "unknown",
			Reason: "this build publishes no ingress status (the daemon has no ingress provider wired)",
		}
	}
	return s.ingressProvider.IngressStatus()
}

// handleIngressCommand implements `tollgate ingress status`. It is read-only:
// it reports what the daemon last measured and never probes, forwards or
// writes anything.
func (s *CLIServer) handleIngressCommand(args []string, flags map[string]string) CLIResponse {
	if len(args) > 0 && args[0] != "status" {
		return CLIResponse{
			Success:   false,
			Error:     "ingress supports only the 'status' action (this feature reports reachability; it does not configure it)",
			Timestamp: time.Now(),
		}
	}
	status := s.ingressStatus()
	return CLIResponse{
		Success:   true,
		Message:   ingressSummary(status),
		Data:      map[string]interface{}{"ingress": status},
		Timestamp: time.Now(),
	}
}
