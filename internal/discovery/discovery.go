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
	"time"
)

const (
	ssdpAddr = "239.255.255.250:1900"
	// WebOSST is the SSDP search target of the webOS second-screen (SSAP) service.
	WebOSST = "urn:lge-com:service:webos-second-screen:1"
	allST   = "ssdp:all"
	// defaultWait is how long one search round collects replies; it is above the MX of 2 s.
	defaultWait = 3 * time.Second
	descLimit   = 1 << 20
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

// finder holds the parts tests replace.
type finder struct {
	target    string        // where multicast searches go
	unicast   string        // the SSDP port for unicast searches
	wait      time.Duration // one search round
	lookupMAC func(ctx context.Context, ip string) (string, error)
	client    *http.Client
}

func newFinder() *finder {
	return &finder{
		target:    ssdpAddr,
		unicast:   "1900",
		wait:      defaultWait,
		lookupMAC: LookupMAC,
		client:    &http.Client{Timeout: 3 * time.Second},
	}
}

func (f *finder) discover(ctx context.Context) ([]Device, error) {
	found, err := f.search(ctx, f.target, WebOSST)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		if found, err = f.search(ctx, f.target, allST); err != nil {
			return nil, err
		}
	}
	devices := make([]Device, 0, len(found))
	for _, d := range found {
		devices = append(devices, f.complete(ctx, d))
	}
	return devices, nil
}

func (f *finder) probe(ctx context.Context, host string) (Device, error) {
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return Device{}, fmt.Errorf("discovery: %q is not an IPv4 address", host)
	}
	found, err := f.search(ctx, net.JoinHostPort(ip.String(), f.unicast), WebOSST)
	if err != nil {
		return Device{}, err
	}
	if len(found) == 0 {
		if found, err = f.discover(ctx); err != nil {
			return Device{}, err
		}
	}
	for _, d := range found {
		if d.Host == ip.String() {
			return f.complete(ctx, d), nil
		}
	}
	return Device{}, fmt.Errorf("discovery: no webOS TV answered at %s", ip)
}

// complete fills the name and model from the UPnP description and the MAC from ARP.
// Both are best effort: a field stays empty when its source fails.
func (f *finder) complete(ctx context.Context, d Device) Device {
	if d.Name == "" && d.Location != "" {
		if desc, err := f.describe(ctx, d); err == nil {
			d.Name = desc.Name
			d.Model = desc.Model
		}
	}
	if d.MAC == "" {
		if mac, err := f.lookupMAC(ctx, d.Host); err == nil {
			d.MAC = mac
		}
	}
	return d
}

// search sends M-SEARCH for st to dst and returns the webOS devices that answered
// within one round, one per IP, in answer order.
func (f *finder) search(ctx context.Context, dst, st string) ([]Device, error) {
	raddr, err := net.ResolveUDPAddr("udp4", dst)
	if err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	conn, err := listen(raddr)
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
	b.WriteString("USER-AGENT: gpt-tv UPnP/1.1\r\n\r\n")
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

// describe fetches the UPnP device description.
func (f *finder) describe(ctx context.Context, d Device) (description, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.Location, http.NoBody)
	if err != nil {
		return description{}, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return description{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return description{}, fmt.Errorf("discovery: %s: %s", d.Location, resp.Status)
	}
	var root struct {
		Device struct {
			FriendlyName string `xml:"friendlyName"`
			ModelName    string `xml:"modelName"`
			ModelNumber  string `xml:"modelNumber"`
		} `xml:"device"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, descLimit)).Decode(&root); err != nil {
		return description{}, fmt.Errorf("discovery: %s: %w", d.Location, err)
	}
	model := strings.TrimSpace(root.Device.ModelNumber)
	if model == "" {
		model = strings.TrimSpace(root.Device.ModelName)
	}
	return description{Name: strings.TrimSpace(root.Device.FriendlyName), Model: model}, nil
}

// listen opens the UDP socket for a search. For multicast it binds to the address of the
// default-route interface and sends the multicast out of that interface, so a VPN or a
// second network does not swallow the search.
func listen(raddr *net.UDPAddr) (*net.UDPConn, error) {
	if !raddr.IP.IsMulticast() {
		return net.ListenUDP("udp4", nil)
	}
	local, err := defaultRouteIP()
	if err != nil {
		return nil, err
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
