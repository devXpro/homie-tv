package discovery

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// ErrNoMAC means the ARP table has no complete entry for the address.
var ErrNoMAC = errors.New("no ARP entry")

// LookupMAC returns the MAC address of ip on the LAN. It sends one unicast datagram to
// the discard port first, so the kernel resolves the address, then reads the kernel's ARP
// table (readARP: a routing-table dump on macOS, /proc/net/arp on Linux) for up to a second.
func LookupMAC(ctx context.Context, ip string) (string, error) {
	addr := net.ParseIP(ip).To4()
	if addr == nil {
		return "", fmt.Errorf("discovery: %q is not an IPv4 address", ip)
	}
	poke(ctx, addr)
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		mac, err := readARP(ctx, addr)
		if err == nil || !errors.Is(err, ErrNoMAC) {
			return mac, err
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("discovery: MAC of %s: %w", addr, ErrNoMAC)
		case <-tick.C:
		}
	}
}

// CachedMAC reads the ARP table for ip without sending anything; it tells whether the
// host answered ARP recently.
func CachedMAC(ctx context.Context, ip string) (string, error) {
	addr := net.ParseIP(ip).To4()
	if addr == nil {
		return "", fmt.Errorf("discovery: %q is not an IPv4 address", ip)
	}
	return readARP(ctx, addr)
}

// poke sends one byte to the discard port; nothing listens there, and that is fine.
func poke(ctx context.Context, ip net.IP) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp4", net.JoinHostPort(ip.String(), "9"))
	if err != nil {
		return
	}
	_, _ = c.Write([]byte{0})
	_ = c.Close()
}

// parseProcARP reads Linux /proc/net/arp:
//
//	IP address       HW type     Flags       HW address            Mask     Device
//	192.0.2.66    0x1         0x2         02:00:00:00:00:01     *        wlan0
func parseProcARP(r io.Reader, ip net.IP) (string, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[0] != ip.String() {
			continue
		}
		if f[2] == "0x0" { // incomplete
			break
		}
		return normalizeMAC(f[3], ip)
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("discovery: %w", err)
	}
	return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
}

// normalizeMAC returns mac as six lower-case two-digit octets, or ErrNoMAC for an
// incomplete or zero entry. It accepts octets without their leading zero ("0:1a:2:...").
func normalizeMAC(mac string, ip net.IP) (string, error) {
	parts := strings.Split(mac, ":")
	if len(parts) != 6 {
		return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
	}
	for i, p := range parts {
		if len(p) == 1 {
			parts[i] = "0" + p
		}
	}
	hw, err := net.ParseMAC(strings.Join(parts, ":"))
	if err != nil {
		return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
	}
	return hardwareMAC(hw, ip)
}

// hardwareMAC returns hw as six lower-case two-digit octets, or ErrNoMAC unless it is a
// usable Ethernet address (six bytes, neither all zeros nor broadcast).
func hardwareMAC(hw net.HardwareAddr, ip net.IP) (string, error) {
	if len(hw) != 6 || hw.String() == "00:00:00:00:00:00" || hw.String() == "ff:ff:ff:ff:ff:ff" {
		return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
	}
	return hw.String(), nil
}
