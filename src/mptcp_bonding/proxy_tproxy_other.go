//go:build !linux

package mptcp_bonding

import (
	"context"
	"fmt"
	"net"
)

func listenTPROXY(_ context.Context, _ string) (net.Listener, error) {
	return nil, fmt.Errorf("mptcp_bonding: TPROXY steering requires Linux")
}
