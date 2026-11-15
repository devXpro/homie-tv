//go:build unix

package discovery

import (
	"net"
	"syscall"
)

// setMulticastIf makes conn send multicast out of the interface that owns local.
func setMulticastIf(conn *net.UDPConn, local net.IP) error {
	rc, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var addr [4]byte
	copy(addr[:], local.To4())
	var serr error
	err = rc.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, addr)
	})
	if err != nil {
		return err
	}
	return serr
}
