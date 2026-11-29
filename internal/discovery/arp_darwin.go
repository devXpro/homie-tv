package discovery

import (
	"context"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/net/route"
)

// readARP reads the ARP entries of the kernel's routing table itself, as arp(8) does, instead of running arp: on
// macOS an arp that a program starts was seen to get no entries at all (local network privacy) where the program's
// own read had them. Under homed even this read can come back empty; the TV then says its MAC address when it pairs.
func readARP(_ context.Context, ip net.IP) (string, error) {
	rib, err := route.FetchRIB(syscall.AF_INET, route.RIBType(syscall.NET_RT_FLAGS), syscall.RTF_LLINFO)
	if err != nil {
		return "", fmt.Errorf("discovery: read the ARP table: %w", err)
	}
	msgs, err := route.ParseRIB(route.RIBType(syscall.NET_RT_FLAGS), rib)
	if err != nil {
		return "", fmt.Errorf("discovery: read the ARP table: %w", err)
	}
	return macFromRIB(msgs, ip)
}

// macFromRIB finds the complete ARP entry of ip among the messages of a routing-table dump. An address can have more
// than one entry (one per interface scope); an incomplete one, still being resolved, has no link-layer address.
func macFromRIB(msgs []route.Message, ip net.IP) (string, error) {
	want := ip.To4()
	for _, m := range msgs {
		rm, ok := m.(*route.RouteMessage)
		if !ok || len(rm.Addrs) <= syscall.RTAX_GATEWAY {
			continue
		}
		dst, ok := rm.Addrs[syscall.RTAX_DST].(*route.Inet4Addr)
		if !ok || !net.IP(dst.IP[:]).Equal(want) {
			continue
		}
		link, ok := rm.Addrs[syscall.RTAX_GATEWAY].(*route.LinkAddr)
		if !ok {
			continue
		}
		if mac, err := hardwareMAC(net.HardwareAddr(link.Addr), ip); err == nil {
			return mac, nil
		}
	}
	return "", fmt.Errorf("discovery: MAC of %s: %w", ip, ErrNoMAC)
}
