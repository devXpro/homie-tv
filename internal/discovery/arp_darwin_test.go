package discovery

import (
	"errors"
	"net"
	"testing"

	"golang.org/x/net/route"
)

func arpEntry(ip [4]byte, mac []byte) *route.RouteMessage {
	return &route.RouteMessage{Addrs: []route.Addr{&route.Inet4Addr{IP: ip}, &route.LinkAddr{Index: 14, Name: "en0", Addr: mac}}}
}

func TestMacFromRIB(t *testing.T) {
	tv := [4]byte{192, 0, 2, 66}
	msgs := []route.Message{
		&route.InterfaceMessage{},                                       // not a route: skipped
		&route.RouteMessage{Addrs: []route.Addr{nil}},                   // no gateway slot: skipped
		arpEntry([4]byte{192, 0, 2, 1}, []byte{0x02, 0, 0, 0, 0, 0x09}), // another host
		arpEntry(tv, nil),                                               // incomplete, still resolving
		arpEntry(tv, []byte{0x02, 0, 0, 0, 0, 0x01}),                    // the complete entry of another scope
	}
	tests := []struct {
		name string
		msgs []route.Message
		ip   string
		want string
	}{
		{"complete entry after an incomplete one", msgs, "192.0.2.66", "02:00:00:00:00:01"},
		{"another host", msgs, "192.0.2.1", "02:00:00:00:00:09"},
		{"no entry", msgs, "192.0.2.99", ""},
		{"only incomplete", msgs[:4], "192.0.2.66", ""},
		{"all zeros", []route.Message{arpEntry(tv, make([]byte, 6))}, "192.0.2.66", ""},
		{"gateway is not a link address", []route.Message{&route.RouteMessage{Addrs: []route.Addr{
			&route.Inet4Addr{IP: tv}, &route.Inet4Addr{IP: [4]byte{192, 0, 2, 1}},
		}}}, "192.0.2.66", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := macFromRIB(tt.msgs, net.ParseIP(tt.ip))
			if got != tt.want || (tt.want == "") != errors.Is(err, ErrNoMAC) {
				t.Errorf("macFromRIB(%s) = %q, %v; want %q", tt.ip, got, err, tt.want)
			}
		})
	}
}

// TestReadARPNoEntry reads the real ARP table: an address from TEST-NET-1 is never in it. It sends nothing.
func TestReadARPNoEntry(t *testing.T) {
	if _, err := readARP(t.Context(), net.ParseIP("192.0.2.250")); !errors.Is(err, ErrNoMAC) {
		t.Fatalf("readARP = %v, want ErrNoMAC", err)
	}
}
