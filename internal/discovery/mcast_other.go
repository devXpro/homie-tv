//go:build !unix

package discovery

import "net"

// setMulticastIf is a no-op where the socket option is not wired up; the OS picks the
// interface.
func setMulticastIf(*net.UDPConn, net.IP) error { return nil }
