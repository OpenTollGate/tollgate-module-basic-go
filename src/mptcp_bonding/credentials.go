package mptcp_bonding

import (
	"context"
	"fmt"
)

// CredentialSource resolves the transport credential for a peer at switch
// time.
//
// Phase 1 uses StaticCredentials (a seed peer's configured value). Phase 2
// adds a source that buys a session with a Cashu token and receives an
// ephemeral Shadowsocks password in the response. The rehomer does not care
// which one it is, and never persists the value.
type CredentialSource interface {
	Credential(ctx context.Context, peer Peer) (string, error)
}

// StaticCredentials returns the peer's configured credential.
type StaticCredentials struct{}

func (StaticCredentials) Credential(_ context.Context, peer Peer) (string, error) {
	if peer.Credential == "" {
		return "", fmt.Errorf("mptcp_bonding: peer %q has no credential and no paid session source is configured", peer.ID)
	}
	return peer.Credential, nil
}

// CredentialSourceFunc adapts a function, which keeps tests small.
type CredentialSourceFunc func(ctx context.Context, peer Peer) (string, error)

func (f CredentialSourceFunc) Credential(ctx context.Context, peer Peer) (string, error) {
	return f(ctx, peer)
}

// SessionProvider is implemented by a CredentialSource that can also return
// the paid session details. The rehomer uses it to adopt a per-session
// endpoint/method (for example an ss-manager port) before starting the
// transport.
type SessionProvider interface {
	Session(peerID string) (Session, bool)
}

// RoutingCredentials chooses the paid source for peers that advertise a mint
// and price, and the static source for seed peers. This lets a deployment mix
// a paid peer list with one legacy seed peer without a second rehomer.
type RoutingCredentials struct {
	Paid   CredentialSource
	Static CredentialSource
}

func (r RoutingCredentials) Credential(ctx context.Context, peer Peer) (string, error) {
	if peer.Mint != "" && peer.PricePerStep > 0 && peer.StepSize > 0 {
		if r.Paid == nil {
			return "", fmt.Errorf("mptcp_bonding: peer %q is paid but no paid source is configured", peer.ID)
		}
		return r.Paid.Credential(ctx, peer)
	}
	if r.Static == nil {
		return "", fmt.Errorf("mptcp_bonding: peer %q has no static credential", peer.ID)
	}
	return r.Static.Credential(ctx, peer)
}
