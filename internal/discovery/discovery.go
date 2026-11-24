// Package discovery finds LG webOS TVs on the LAN: SSDP search, the UPnP device
// description for the name and model, and the ARP table for the MAC address.
package discovery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	ssdpAddr = "239.255.255.250:1900"
	// WebOSST is the SSDP search target of the webOS second-screen (SSAP) service.
	WebOSST = "urn:lge-com:service:webos-second-screen:1"
	allST   = "ssdp:all"
	// defaultWait is how long one search round collects replies; it is above the MX of 2 s.
	defaultWait = 3 * time.Second
	// defaultFillWait bounds filling in the TVs found, all at once: the description (3 s client timeout) and the
	// MAC (about 1 s). With up to two search rounds, Discover takes at most 2×3 + 4 = 10 s.
	defaultFillWait = 4 * time.Second
	descLimit       = 1 << 20
)

// Device is one TV found on the LAN.
type Device struct {
	Host     string `json:"host"`            // IPv4 address
	Name     string `json:"name,omitempty"`  // UPnP friendlyName, e.g. "[LG] webOS TV UJ634V"
	Model    string `json:"model,omitempty"` // UPnP modelNumber (or modelName), e.g. "49UJ634V-ZD"
	MAC      string `json:"mac,omitempty"`   // from the ARP table; empty if it could not be read
	Location string `json:"-"`               // URL of the UPnP description
	Server   string `json:"-"`               // the SSDP SERVER header
}

// Discover searches the LAN for webOS TVs: first for the webOS second-screen service,
// then, if nothing answered, for every SSDP device whose SERVER header names webOS.
func Discover(ctx context.Context) ([]Device, error) {
	return newFinder().discover(ctx)
}

// Probe looks at one host: a unicast SSDP search, then a LAN-wide one if the host does
// not answer unicast. It fails when the host does not show up as a webOS TV.
func Probe(ctx context.Context, host string) (Device, error) {
	return newFinder().probe(ctx, host)
}

// finder holds the parts tests replace. describe and lookupMAC must return soon after ctx is done.
type finder struct {
	target    string        // where multicast searches go
	unicast   string        // the SSDP port for unicast searches
	wait      time.Duration // one search round
	fillWait  time.Duration // filling in all the devices found
	describe  func(ctx context.Context, location string) (description, error)
	lookupMAC func(ctx context.Context, ip string) (string, error)
}

func newFinder() *finder {
	client := &http.Client{
		Timeout: 3 * time.Second,
		// parseReply keeps LOCATION only on the TV's own IP; a redirect would take describe elsewhere, so a 3xx
		// comes back as it is and fails as a status other than 200.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &finder{
		target:   ssdpAddr,
		unicast:  "1900",
		wait:     defaultWait,
		fillWait: defaultFillWait,
		describe: func(ctx context.Context, location string) (description, error) {
			return describe(ctx, client, location)
		},
		lookupMAC: LookupMAC,
	}
}

func (f *finder) discover(ctx context.Context) ([]Device, error) {
	found, err := f.find(ctx, nil)
	if err != nil {
		return nil, err
	}
	return f.fill(ctx, found), nil
}

// find searches the LAN for webOS TVs: first for the webOS service, then, if nothing answered, for every SSDP
// device. near is the TV the caller looks for, or nil.
func (f *finder) find(ctx context.Context, near net.IP) ([]Device, error) {
	found, err := f.search(ctx, f.target, WebOSST, near)
	if err != nil || len(found) > 0 {
		return found, err
	}
	return f.search(ctx, f.target, allST, near)
}

func (f *finder) probe(ctx context.Context, host string) (Device, error) {
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return Device{}, fmt.Errorf("discovery: %q is not an IPv4 address", host)
	}
	found, err := f.search(ctx, net.JoinHostPort(ip.String(), f.unicast), WebOSST, ip)
	if err != nil {
		return Device{}, err
	}
	if len(found) == 0 {
		if found, err = f.find(ctx, ip); err != nil {
			return Device{}, err
		}
	}
	for _, d := range found {
		if d.Host == ip.String() {
			return f.fill(ctx, []Device{d})[0], nil
		}
	}
	return Device{}, fmt.Errorf("discovery: no webOS TV answered at %s", ip)
}

// fill completes all the devices at once and returns them in the same order. It waits at most fillWait: a device
// whose lookups have not finished by then keeps the fields it has.
func (f *finder) fill(ctx context.Context, found []Device) []Device {
	ctx, cancel := context.WithTimeout(ctx, f.fillWait)
	defer cancel()
	devices := make([]Device, len(found))
	var wg sync.WaitGroup
	for i, d := range found {
		wg.Go(func() { devices[i] = f.complete(ctx, d) })
	}
	wg.Wait()
	return devices
}

// complete fills the name and model from the UPnP description and the MAC from ARP, both at once, so a slow
// description does not hold up the MAC. Both are best effort: a field stays empty when its source fails.
func (f *finder) complete(ctx context.Context, d Device) Device {
	var wg sync.WaitGroup
	if d.Name == "" && d.Location != "" {
		wg.Go(func() {
			if desc, err := f.describe(ctx, d.Location); err == nil {
				d.Name, d.Model = desc.Name, desc.Model
			}
		})
	}
	if d.MAC == "" {
		wg.Go(func() {
			if mac, err := f.lookupMAC(ctx, d.Host); err == nil {
				d.MAC = mac
			}
		})
	}
	wg.Wait()
	return d
}

// search sends M-SEARCH for st to dst and returns the webOS devices that answered within one round, one per IP, in
// answer order. near, if known, is the TV the caller looks for; a multicast search goes out on its subnet.
func (f *finder) search(ctx context.Context, dst, st string, near net.IP) ([]Device, error) {
	raddr, err := net.ResolveUDPAddr("udp4", dst)
	if err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	conn, err := listen(raddr, near)
	if err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	defer conn.Close()

	msg := mSearch(dst, st, raddr.IP.IsMulticast())
	for range 2 { // UDP may drop one
		if _, err := conn.WriteTo(msg, raddr); err != nil {
			return nil, fmt.Errorf("discovery: send M-SEARCH: %w", err)
		}
	}

	deadline := time.Now().Add(f.wait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()

	var out []Device
	seen := map[string]bool{}
	buf := make([]byte, 4096)
	for {
		n, from, err := conn.ReadFrom(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return out, nil
			}
			return out, fmt.Errorf("discovery: %w", err)
		}
		d, ok := parseReply(buf[:n], from)
		if ok && !seen[d.Host] {
			seen[d.Host] = true
			out = append(out, d)
		}
	}
}

func mSearch(host, st string, multicast bool) []byte {
	var b strings.Builder
	b.WriteString("M-SEARCH * HTTP/1.1\r\n")
	b.WriteString("HOST: " + host + "\r\n")
	b.WriteString("MAN: \"ssdp:discover\"\r\n")
	if multicast {
		b.WriteString("MX: 2\r\n")
	}
	b.WriteString("ST: " + st + "\r\n")
	b.WriteString("USER-AGENT: homie-tv UPnP/1.1\r\n\r\n")
	return []byte(b.String())
}

// parseReply accepts an SSDP search reply from a webOS TV: its ST is the webOS service,
// or its SERVER header names webOS (for ssdp:all replies). The device is the sender's
// IP; a LOCATION on another host is dropped, so describe never leaves that IP.
func parseReply(b []byte, from net.Addr) (Device, bool) {
	ua, ok := from.(*net.UDPAddr)
	if !ok || ua.IP.To4() == nil {
		return Device{}, false
	}
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(b)), nil)
	if err != nil {
		return Device{}, false
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Device{}, false
	}
	server := resp.Header.Get("Server")
	if !strings.EqualFold(resp.Header.Get("St"), WebOSST) && !strings.Contains(strings.ToLower(server), "webos") {
		return Device{}, false
	}
	d := Device{Host: ua.IP.To4().String(), Server: server}
	if loc, err := url.Parse(resp.Header.Get("Location")); err == nil && loc.Scheme == "http" && loc.Hostname() == d.Host {
		d.Location = loc.String()
	}
	return d, true
}

type description struct {
	Name  string
	Model string
}

// describe fetches the UPnP device description at location.
func describe(ctx context.Context, client *http.Client, location string) (description, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, http.NoBody)
	if err != nil {
		return description{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return description{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return description{}, fmt.Errorf("discovery: %s: %s", location, resp.Status)
	}
	var root struct {
		Device struct {
			FriendlyName string `xml:"friendlyName"`
			ModelName    string `xml:"modelName"`
			ModelNumber  string `xml:"modelNumber"`
		} `xml:"device"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, descLimit)).Decode(&root); err != nil {
		return description{}, fmt.Errorf("discovery: %s: %w", location, err)
	}
	model := strings.TrimSpace(root.Device.ModelNumber)
	if model == "" {
		model = strings.TrimSpace(root.Device.ModelName)
	}
	return description{Name: strings.TrimSpace(root.Device.FriendlyName), Model: model}, nil
}

// listen opens the UDP socket for a search. A unicast search goes where the kernel routes it. A multicast search
// has no route to follow: it binds to the address multicastIP picks and leaves through that interface.
func listen(raddr *net.UDPAddr, near net.IP) (*net.UDPConn, error) {
	if !raddr.IP.IsMulticast() {
		return net.ListenUDP("udp4", nil)
	}
	addrs, _ := localAddrs() // without the list, the default route decides alone
	route, routeErr := defaultRouteIP()
	local := multicastIP(addrs, route, near)
	if local == nil {
		return nil, fmt.Errorf("no LAN interface to search from: %w", routeErr)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: local})
	if err != nil {
		return nil, err
	}
	if err := setMulticastIf(conn, local); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("multicast interface %s: %w", local, err)
	}
	return conn, nil
}

// ifaceAddr is an IPv4 address of a local interface: this host's address and the network's mask, with the
// interface's flags.
type ifaceAddr struct {
	net.IPNet
	Flags net.Flags
}

// lan reports whether a search can go out on the interface: it is up and multicast-capable, and it is neither
// loopback nor a point-to-point link such as a VPN tunnel (utun on macOS).
func (a ifaceAddr) lan() bool {
	return a.Flags&net.FlagUp != 0 && a.Flags&net.FlagMulticast != 0 &&
		a.Flags&(net.FlagLoopback|net.FlagPointToPoint) == 0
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

// multicastIP picks the local address a multicast search goes out from, or nil if there is none:
//
//  1. with near (the TV the caller looks for), the address on the LAN interface whose network holds it;
//  2. the default-route address, unless that sits on a point-to-point link: a full-tunnel VPN takes the
//     default route, and a search sent into the tunnel never reaches the LAN;
//  3. the first private (RFC 1918) address on a LAN interface;
//  4. the default-route address after all.
//
// addrs are this host's addresses (see localAddrs); route is its address on the default route, nil if none.
func multicastIP(addrs []ifaceAddr, route, near net.IP) net.IP {
	if near != nil {
		for _, a := range addrs {
			if a.lan() && a.Contains(near) {
				return a.IP
			}
		}
	}
	tunnel := false
	for _, a := range addrs {
		if a.IP.Equal(route) && a.Flags&net.FlagPointToPoint != 0 {
			tunnel = true
		}
	}
	if route != nil && !tunnel {
		return route
	}
	for _, a := range addrs {
		if a.lan() && a.IP.IsPrivate() {
			return a.IP
		}
	}
	return route
}

// defaultRouteIP returns this host's IPv4 address on the default route. A UDP "dial"
// sends nothing; it only asks the kernel for the route.
func defaultRouteIP() (net.IP, error) {
	c, err := net.Dial("udp4", "192.0.2.1:9") // TEST-NET-1, routed by the default route
	if err != nil {
		return nil, fmt.Errorf("no default route: %w", err)
	}
	defer c.Close()
	ua, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok || ua.IP.To4() == nil {
		return nil, errors.New("no IPv4 address on the default route")
	}
	return ua.IP.To4(), nil
}
