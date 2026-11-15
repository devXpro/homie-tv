// Package wol sends Wake-on-LAN magic packets.
package wol

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
)

// DefaultAddr is the limited broadcast address on the discard port; every WoL listener accepts it.
const DefaultAddr = "255.255.255.255:9"

// Packet builds the magic packet for mac: six 0xFF bytes followed by the MAC repeated 16 times.
func Packet(mac string) ([]byte, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return nil, fmt.Errorf("wol: %w", err)
	}
	if len(hw) != 6 {
		return nil, fmt.Errorf("wol: %q is not a 6-byte MAC", mac)
	}
	p := bytes.Repeat([]byte{0xff}, 6)
	for range 16 {
		p = append(p, hw...)
	}
	return p, nil
}

// Send sends the magic packet for mac to every addr (host:port), or to DefaultAddr if none is given. It fails only
// when no packet could be sent.
func Send(ctx context.Context, mac string, addrs ...string) error {
	p, err := Packet(mac)
	if err != nil {
		return err
	}
	if len(addrs) == 0 {
		addrs = []string{DefaultAddr}
	}
	var errs []error
	for _, addr := range addrs {
		if err := send(ctx, p, addr); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) == len(addrs) {
		return errors.Join(errs...)
	}
	return nil
}

func send(ctx context.Context, p []byte, addr string) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp4", addr)
	if err != nil {
		return fmt.Errorf("wol: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Write(p); err != nil {
		return fmt.Errorf("wol: send to %s: %w", addr, err)
	}
	return nil
}

// Addrs returns where to send the magic packet for a device at host (an IPv4 address): DefaultAddr and, when it can
// be worked out, the directed broadcast of host's subnet on the same port. The limited broadcast leaves through one
// interface only, usually the default route's; behind a full-tunnel VPN that is the tunnel, and the packet never
// reaches the LAN. A directed broadcast follows the route to host's subnet.
func Addrs(host string) []string {
	out := []string{DefaultAddr}
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return out
	}
	addrs, _ := localAddrs() // without them, the limited broadcast goes alone
	route, _ := routeIP(ip)
	if b := directedBroadcast(ip, addrs, route); b != nil && !b.Equal(net.IPv4bcast) {
		out = append(out, net.JoinHostPort(b.String(), "9"))
	}
	return out
}

// ifaceAddr is an IPv4 address of a local interface: this host's address and the network's mask, with the
// interface's flags.
type ifaceAddr struct {
	net.IPNet
	Flags net.Flags
}

// broadcasts reports whether a directed broadcast can go out on the interface: it is up, broadcast-capable and not
// loopback, and its network has room for a broadcast address (a /30 or wider).
func (a ifaceAddr) broadcasts() bool {
	ones, bits := a.Mask.Size()
	return a.Flags&net.FlagUp != 0 && a.Flags&net.FlagBroadcast != 0 && a.Flags&net.FlagLoopback == 0 &&
		bits-ones >= 2
}

// localAddrs lists the IPv4 addresses of this host's interfaces.
func localAddrs() ([]ifaceAddr, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []ifaceAddr
	for _, ifc := range ifs {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				out = append(out, ifaceAddr{IPNet: net.IPNet{IP: n.IP.To4(), Mask: n.Mask}, Flags: ifc.Flags})
			}
		}
	}
	return out, nil
}

// routeIP returns this host's address on the route to dst. A UDP "dial" sends nothing; it only asks the kernel.
func routeIP(dst net.IP) (net.IP, error) {
	c, err := net.Dial("udp4", net.JoinHostPort(dst.String(), "9"))
	if err != nil {
		return nil, err
	}
	defer c.Close()
	ua, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok || ua.IP.To4() == nil {
		return nil, errors.New("no IPv4 address on the route")
	}
	return ua.IP.To4(), nil
}

// directedBroadcast returns the broadcast address of tv's subnet, or nil. The subnet is the network of the local
// interface that holds tv. Failing that, it is tv under the mask of the interface the kernel routes tv through (route
// is this host's address there): a TV on another subnet, behind a router that may forward directed broadcasts.
func directedBroadcast(tv net.IP, addrs []ifaceAddr, route net.IP) net.IP {
	for _, a := range addrs {
		if a.broadcasts() && a.Contains(tv) {
			return broadcast(tv, a.Mask)
		}
	}
	for _, a := range addrs {
		if a.broadcasts() && route != nil && a.IP.Equal(route) {
			return broadcast(tv, a.Mask)
		}
	}
	return nil
}

// broadcast returns the last address of ip's network under mask.
func broadcast(ip net.IP, mask net.IPMask) net.IP {
	ip = ip.To4()
	if len(mask) == net.IPv6len {
		mask = mask[12:]
	}
	b := make(net.IP, net.IPv4len)
	for i := range b {
		b[i] = ip[i] | ^mask[i]
	}
	return b
}
