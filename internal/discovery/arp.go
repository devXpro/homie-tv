package discovery

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// ErrNoMAC means the ARP table has no complete entry for the address.
var ErrNoMAC = errors.New("no ARP entry")

// LookupMAC returns the MAC address of ip on the LAN. It sends one unicast datagram to
// the discard port first, so the kernel resolves the address, then reads the ARP table
// (`arp -n` on macOS, /proc/net/arp on Linux) for up to a second.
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

func readARP(ctx context.Context, ip net.IP) (string, error) {
	if runtime.GOOS == "linux" {
		f, err := os.Open("/proc/net/arp")
		if err != nil {
			return "", fmt.Errorf("discovery: %w", err)
		}
		defer f.Close()
		return parseProcARP(f, ip)
	}
	// A fixed path, not a PATH lookup; ip is a parsed IPv4 address, so the argument is a plain dotted quad.
	out, err := exec.CommandContext(ctx, "/usr/sbin/arp", "-n", ip.String()).Output() //nolint:gosec // validated IP
	if err != nil {
		// arp exits non-zero when it has no entry on some systems.
		if len(out) == 0 {
			return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
		}
	}
	return parseBSDARP(string(out), ip)
}

// parseBSDARP reads the output of `arp -n <ip>` on macOS and the BSDs:
//
//	? (192.168.68.66) at 20:3d:bd:38:e1:c8 on en0 ifscope [ethernet]
//
// macOS drops leading zeros in each octet ("0:1a:2:..."); the result is normalized.
func parseBSDARP(out string, ip net.IP) (string, error) {
	want := "(" + ip.String() + ")"
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		for i := 0; i+2 < len(f); i++ {
			if f[i] == want && f[i+1] == "at" {
				return normalizeMAC(f[i+2], ip)
			}
		}
	}
	return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
}

// parseProcARP reads Linux /proc/net/arp:
//
//	IP address       HW type     Flags       HW address            Mask     Device
//	192.168.68.66    0x1         0x2         20:3d:bd:38:e1:c8     *        wlan0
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
// incomplete or zero entry.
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
	if err != nil || len(hw) != 6 {
		return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
	}
	if hw.String() == "00:00:00:00:00:00" || hw.String() == "ff:ff:ff:ff:ff:ff" {
		return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
	}
	return hw.String(), nil
}
