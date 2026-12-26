//go:build linux

package mptcp_bonding

import (
	"context"
	"net"
	"syscall"
)

// ipTransparent is Linux's IP_TRANSPARENT socket option (include/uapi/linux/in.h).
// It lets the listener bind the TPROXY-diverted connection's original socket
// tuple so LocalAddr() reports the client's intended destination.
const ipTransparent = 19

func listenTPROXY(ctx context.Context, addr string) (net.Listener, error) {
	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var sockErr error
			if err := c.Control(func(fd uintptr) {
				sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_IP, ipTransparent, 1)
				if sockErr == nil {
					_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
				}
			}); err != nil {
				return err
			}
			return sockErr
		},
	}
	lc.SetMultipathTCP(false)
	return lc.Listen(ctx, "tcp", addr)
}
