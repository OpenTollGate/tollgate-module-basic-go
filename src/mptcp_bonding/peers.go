package mptcp_bonding

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultMethod is the cipher used when a peer does not name one.
const DefaultMethod = "chacha20-ietf-poly1305"

// Peer is one candidate de-aggregation server.
//
// A peer is addressed by Endpoint (host:port) and identified by ID. The ID is
// what an operator sees in `bond status`; it defaults to the endpoint when the
// config does not name one.
//
// Credential is intentionally optional. A static seed peer may carry one, but a
// paid peer receives an ephemeral Shadowsocks password from the session
// response and must never persist it in the config. The rehomer asks a
// CredentialSource for the value at switch time.
type Peer struct {
	ID       string `json:"id,omitempty"`
	Endpoint string `json:"endpoint"`
	Method   string `json:"method,omitempty"`

	// Credential is a static fallback (seed peers). Runtime, per-session
	// credentials come from a CredentialSource and are never written here.
	Credential string `json:"credential,omitempty"`

	// Mint, PricePerStep and StepSize are the advertised payment terms.
	// They are informational unless the operator asks for cost-based ranking;
	// a peer without both price and step size is still selectable by priority
	// and health.
	Mint            string `json:"mint,omitempty"`
	Metric          string `json:"metric,omitempty"`
	PricePerStep    uint64 `json:"price_per_step,omitempty"`
	StepSize        uint64 `json:"step_size,omitempty"`
	MinSteps        uint64 `json:"min_steps,omitempty"`
	PaymentEndpoint string `json:"payment_endpoint,omitempty"`

	// Priority is an operator override. Higher wins before price is compared.
	Priority int `json:"priority,omitempty"`

	// Transport is "advertised-address" or "proxy-terminated"; empty inherits
	// the top-level transport.
	Transport string `json:"transport,omitempty"`
}

// EffectivePeers returns the peers to consider, applying defaults.
//
// Legacy configs (a single `server` + `password`) are synthesised into one
// peer, so the rehomer has one shape to reason about and nothing about an
// existing config changes.
func (c *Config) EffectivePeers() []Peer {
	if c == nil {
		return nil
	}
	if len(c.Peers) > 0 {
		out := make([]Peer, len(c.Peers))
		copy(out, c.Peers)
		for i := range out {
			c.applyPeerDefaults(&out[i])
		}
		return out
	}
	if strings.TrimSpace(c.Server) != "" {
		p := Peer{
			ID:         c.Server,
			Endpoint:   c.Server,
			Method:     c.Method,
			Credential: c.Password,
			Transport:  c.EffectiveTransport(),
		}
		c.applyPeerDefaults(&p)
		return []Peer{p}
	}
	return nil
}

func (c *Config) applyPeerDefaults(p *Peer) {
	if strings.TrimSpace(p.ID) == "" {
		p.ID = p.Endpoint
	}
	if strings.TrimSpace(p.Method) == "" {
		if strings.TrimSpace(c.Method) != "" {
			p.Method = c.Method
		} else {
			p.Method = DefaultMethod
		}
	}
	if strings.TrimSpace(p.Transport) == "" {
		p.Transport = c.EffectiveTransport()
	}
}

// validatePeers checks every configured peer and rejects duplicates.
//
// A credential is NOT required here: the paid path supplies one per session,
// and a seed peer without one must fail at switch time (loudly) rather than
// make the whole config unloadable. The legacy path keeps its old, stricter
// password check in Validate.
func (c *Config) validatePeers() error {
	peers := c.Peers
	if len(peers) == 0 {
		return nil
	}
	seenID := make(map[string]bool, len(peers))
	seenEndpoint := make(map[string]bool, len(peers))
	for i := range peers {
		p := peers[i]
		c.applyPeerDefaults(&p)
		if err := validatePeer(p, i); err != nil {
			return err
		}
		if seenID[p.ID] {
			return fmt.Errorf("mptcp_bonding: peers[%d].id %q is listed twice", i, p.ID)
		}
		seenID[p.ID] = true
		if seenEndpoint[p.Endpoint] {
			return fmt.Errorf("mptcp_bonding: peers[%d].endpoint %q is listed twice", i, p.Endpoint)
		}
		seenEndpoint[p.Endpoint] = true
	}
	return nil
}

func validatePeer(p Peer, i int) error {
	if strings.TrimSpace(p.Endpoint) == "" {
		return fmt.Errorf("mptcp_bonding: peers[%d].endpoint is required", i)
	}
	host, portStr, err := net.SplitHostPort(p.Endpoint)
	if err != nil {
		return fmt.Errorf("mptcp_bonding: peers[%d].endpoint must be host:port: %w", i, err)
	}
	if host == "" {
		return fmt.Errorf("mptcp_bonding: peers[%d].endpoint host is empty", i)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("mptcp_bonding: peers[%d].endpoint port %q is not a valid port", i, portStr)
	}
	if strings.TrimSpace(p.Method) == "" {
		return fmt.Errorf("mptcp_bonding: peers[%d].method is required", i)
	}
	switch p.Transport {
	case "", TransportAdvertisedAddress, TransportProxyTerminated:
	default:
		return fmt.Errorf("mptcp_bonding: peers[%d].transport %q is unknown (want %q or %q)",
			i, p.Transport, TransportAdvertisedAddress, TransportProxyTerminated)
	}
	switch p.Metric {
	case "", "bytes", "milliseconds":
	default:
		return fmt.Errorf("mptcp_bonding: peers[%d].metric %q is unknown (want bytes or milliseconds)", i, p.Metric)
	}
	if (p.PricePerStep == 0) != (p.StepSize == 0) {
		return fmt.Errorf("mptcp_bonding: peers[%d] must set both price_per_step and step_size, or neither", i)
	}
	if p.PaymentEndpoint != "" {
		u, err := url.Parse(p.PaymentEndpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("mptcp_bonding: peers[%d].payment_endpoint %q is not an http(s) URL", i, p.PaymentEndpoint)
		}
	}
	return nil
}

// PaymentURL is the Cashu session endpoint for this peer. An explicit
// payment_endpoint wins; otherwise the payment port is the peer host on :2121.
func (p Peer) PaymentURL() string {
	if strings.TrimSpace(p.PaymentEndpoint) != "" {
		return p.PaymentEndpoint
	}
	host, _, err := net.SplitHostPort(p.Endpoint)
	if err != nil || host == "" {
		return ""
	}
	return "http://" + net.JoinHostPort(host, "2121") + "/"
}

// peerEndpoints returns every configured far end, for routing exclusions.
func (c *Config) peerEndpoints() []string {
	peers := c.EffectivePeers()
	out := make([]string, 0, len(peers))
	for _, p := range peers {
		if host, _, err := net.SplitHostPort(p.Endpoint); err == nil && host != "" {
			out = append(out, host)
		}
	}
	return out
}

// activeSelection is the non-secret state the file applier publishes.
//
// It deliberately has no credential: a runtime secret must not be written to a
// world-readable state file. The apply command receives the credential on
// stdin instead.
type activeSelection struct {
	PeerID    string    `json:"peer_id"`
	Endpoint  string    `json:"endpoint"`
	Method    string    `json:"method"`
	Transport string    `json:"transport"`
	UpdatedAt time.Time `json:"updated_at"`
}
