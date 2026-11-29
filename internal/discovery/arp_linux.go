package discovery

import (
	"context"
	"fmt"
	"net"
	"os"
)

// readARP reads the ARP table from /proc/net/arp.
func readARP(_ context.Context, ip net.IP) (string, error) {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return "", fmt.Errorf("discovery: %w", err)
	}
	defer f.Close()
	return parseProcARP(f, ip)
}
