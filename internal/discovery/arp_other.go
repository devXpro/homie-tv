//go:build !linux && !darwin

package discovery

import (
	"context"
	"fmt"
	"net"
)

// readARP has no ARP table to read on this system.
func readARP(_ context.Context, ip net.IP) (string, error) {
	return "", fmt.Errorf("discovery: MAC of %s: %w (no ARP table on this system)", ip, ErrNoMAC)
}
