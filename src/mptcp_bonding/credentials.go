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
