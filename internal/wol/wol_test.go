package wol

import (
	"bytes"
	"context"
	"net"
	"slices"
	"testing"
	"time"
)

func TestPacket(t *testing.T) {
	p, err := Packet("20:3d:bd:38:e1:c8")
	if err != nil {
		t.Fatal(err)
	}
	mac := []byte{0x20, 0x3d, 0xbd, 0x38, 0xe1, 0xc8}
	want := append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(mac, 16)...)
	if !bytes.Equal(p, want) {
		t.Errorf("Packet() = % x\nwant % x", p, want)
	}
}

func TestPacketBadMAC(t *testing.T) {
	for _, mac := range []string{"", "nope", "00:00:5e:10:00:00:00:01"} {
		if _, err := Packet(mac); err == nil {
			t.Errorf("Packet(%q) returned no error", mac)
		}
	}
}

func TestSend(t *testing.T) {
	ln, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	const mac = "20:3d:bd:38:e1:c8"
	if err := Send(context.Background(), mac, ln.LocalAddr().String()); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	if err := ln.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	n, _, err := ln.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := Packet(mac)
	if !bytes.Equal(buf[:n], want) {
		t.Errorf("received % x\nwant % x", buf[:n], want)
	}
}

// TestSendToSeveral: every address gets the packet, and one that fails does not stop the others.
func TestSendToSeveral(t *testing.T) {
	const mac = "20:3d:bd:38:e1:c8"
	want, _ := Packet(mac)
	var addrs []string
	var listeners []net.PacketConn
	for range 2 {
		ln, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		listeners = append(listeners, ln)
		addrs = append(addrs, ln.LocalAddr().String())
	}
	if err := Send(t.Context(), mac, addrs[0], "no-port", addrs[1]); err != nil {
		t.Fatalf("Send() = %v; one bad address must not fail the others", err)
	}
	for i, ln := range listeners {
		if err := ln.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 256)
		n, _, err := ln.ReadFrom(buf)
		if err != nil || !bytes.Equal(buf[:n], want) {
			t.Errorf("listener %d: % x, %v", i, buf[:n], err)
		}
	}
	if err := Send(t.Context(), mac, "no-port", "also-no-port"); err == nil {
		t.Error("Send() to bad addresses only returned no error")
	}
}

func TestDirectedBroadcast(t *testing.T) {
	const (
		lanFlags = net.FlagUp | net.FlagBroadcast | net.FlagMulticast | net.FlagRunning
		tunFlags = net.FlagUp | net.FlagPointToPoint | net.FlagMulticast | net.FlagRunning // utun on macOS
	)
	addr := func(cidr string, flags net.Flags) ifaceAddr {
		ip, n, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		return ifaceAddr{IPNet: net.IPNet{IP: ip.To4(), Mask: n.Mask}, Flags: flags}
	}
	var (
		lo   = addr("127.0.0.1/8", net.FlagUp|net.FlagLoopback|net.FlagMulticast|net.FlagRunning)
		wifi = addr("192.168.68.10/22", lanFlags)
		eth  = addr("10.0.0.5/24", lanFlags)
		vpn  = addr("10.8.0.2/32", tunFlags)
		down = addr("192.168.1.5/24", net.FlagBroadcast|net.FlagMulticast)
		p2p  = addr("192.168.5.0/31", lanFlags)
	)
	tests := []struct {
		name      string
		addrs     []ifaceAddr
		tv, route string
		want      string // "" for none
	}{
		{"the TV's subnet", []ifaceAddr{lo, wifi}, "192.168.68.66", "192.168.68.10", "192.168.71.255"},
		{"behind a full-tunnel VPN", []ifaceAddr{lo, vpn, wifi}, "192.168.68.66", "10.8.0.2", "192.168.71.255"},
		{"another subnet: the mask of the routed interface", []ifaceAddr{lo, eth}, "10.0.7.66", "10.0.0.5", "10.0.7.255"},
		{"another subnet through a tunnel", []ifaceAddr{lo, vpn, eth}, "172.16.0.66", "10.8.0.2", ""},
		{"no route either", []ifaceAddr{lo, eth}, "172.16.0.66", "", ""},
		{"an interface that is down", []ifaceAddr{lo, down}, "192.168.1.66", "", ""},
		{"a /31 link has no broadcast address", []ifaceAddr{lo, p2p}, "192.168.5.1", "192.168.5.0", ""},
		{"loopback", []ifaceAddr{lo}, "127.0.0.2", "127.0.0.1", ""},
		{"no interface list", nil, "192.168.68.66", "192.168.68.10", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := directedBroadcast(net.ParseIP(tt.tv).To4(), tt.addrs, net.ParseIP(tt.route).To4())
			if (got == nil) != (tt.want == "") || (got != nil && got.String() != tt.want) {
				t.Errorf("directedBroadcast() = %v, want %q", got, tt.want)
			}
		})
	}
}

// TestAddrsWithoutASubnet: with no broadcast-capable interface to match, the limited broadcast goes alone. Loopback
// and anything that is not an IPv4 address never match, whatever the host's interfaces are.
func TestAddrsWithoutASubnet(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "tv.lan", "", "::1"} {
		if got := Addrs(host); !slices.Equal(got, []string{DefaultAddr}) {
			t.Errorf("Addrs(%q) = %v, want [%s]", host, got, DefaultAddr)
		}
	}
}
