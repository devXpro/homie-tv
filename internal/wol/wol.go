// Package wol sends Wake-on-LAN magic packets.
package wol

import (
	"bytes"
	"context"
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

// Send sends the magic packet for mac to addr (host:port), or to DefaultAddr if addr is empty.
func Send(ctx context.Context, mac, addr string) error {
	p, err := Packet(mac)
	if err != nil {
		return err
	}
	if addr == "" {
		addr = DefaultAddr
	}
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
