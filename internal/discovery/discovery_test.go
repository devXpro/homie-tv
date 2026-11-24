package discovery

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const descXML = `<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
  <specVersion><major>1</major><minor>0</minor></specVersion>
  <device>
    <deviceType>urn:schemas-upnp-org:device:Basic:1</deviceType>
    <friendlyName>[LG] webOS TV UJ634V</friendlyName>
    <manufacturer>LG Electronics</manufacturer>
    <modelName>LG TV</modelName>
    <modelNumber>49UJ634V-ZD</modelNumber>
  </device>
</root>`

// fakeSSDP answers M-SEARCH on a local UDP port. replies maps a search target to the
// SSDP reply headers for it; a missing target gets no answer.
type fakeSSDP struct {
	addr     string
	searches chan string // the ST of every M-SEARCH
}

func newFakeSSDP(t *testing.T, replies map[string][]string) *fakeSSDP {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	f := &fakeSSDP{addr: pc.LocalAddr().String(), searches: make(chan string, 64)}
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			req, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(buf[:n])))
			if err != nil || req.Method != "M-SEARCH" || req.Header.Get("Man") != `"ssdp:discover"` {
				continue
			}
			st := req.Header.Get("St")
			f.searches <- st
			for _, r := range replies[st] {
				_, _ = pc.WriteTo([]byte("HTTP/1.1 200 OK\r\n"+r+"\r\n"), from)
			}
		}
	}()
	return f
}

func descServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/desc.xml" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(descXML))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/desc.xml"
}

func testFinder(target string) *finder {
	f := newFinder()
	f.target = target
	_, f.unicast, _ = net.SplitHostPort(target)
	f.wait = 300 * time.Millisecond
	f.lookupMAC = func(_ context.Context, ip string) (string, error) {
		if ip == "127.0.0.1" {
			return "20:3d:bd:38:e1:c8", nil
		}
		return "", ErrNoMAC
	}
	return f
}

func reply(st, server, location string) string {
	return fmt.Sprintf("CACHE-CONTROL: max-age=1800\r\nLOCATION: %s\r\nSERVER: %s\r\nST: %s\r\nUSN: uuid:x::%s\r\n", location, server, st, st)
}

func TestDiscoverWebOSService(t *testing.T) {
	loc := descServer(t)
	ssdp := newFakeSSDP(t, map[string][]string{
		WebOSST: {reply(WebOSST, "WebOS/1.5 UPnP/1.0 webOSTV/1.0", loc)},
	})
	got, err := testFinder(ssdp.addr).discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Device{{
		Host: "127.0.0.1", Name: "[LG] webOS TV UJ634V", Model: "49UJ634V-ZD", MAC: "20:3d:bd:38:e1:c8",
		Location: loc, Server: "WebOS/1.5 UPnP/1.0 webOSTV/1.0",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("discover() = %+v\nwant %+v", got, want)
	}
	if st := <-ssdp.searches; st != WebOSST {
		t.Errorf("first search for %q, want %q", st, WebOSST)
	}
}

func TestDiscoverFallsBackToAll(t *testing.T) {
	loc := descServer(t)
	ssdp := newFakeSSDP(t, map[string][]string{
		allST: {
			reply("urn:schemas-upnp-org:device:MediaRenderer:1", "Linux/4.4 UPnP/1.0 Sonos/70", loc),
			reply("urn:schemas-upnp-org:device:MediaRenderer:1", "WebOS/1.5 UPnP/1.0 webOSTV/1.0", loc),
		},
	})
	got, err := testFinder(ssdp.addr).discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Model != "49UJ634V-ZD" {
		t.Fatalf("discover() = %+v, want the webOS TV only", got)
	}
	var searched []string
	for range 4 { // each round sends the search twice
		searched = append(searched, <-ssdp.searches)
	}
	if want := []string{WebOSST, WebOSST, allST, allST}; !reflect.DeepEqual(searched, want) {
		t.Errorf("searches = %v, want %v", searched, want)
	}
}

func TestDiscoverNothing(t *testing.T) {
	ssdp := newFakeSSDP(t, map[string][]string{
		allST: {reply("upnp:rootdevice", "Linux UPnP/1.0 Sonos/70", "http://127.0.0.1:1/x.xml")},
	})
	got, err := testFinder(ssdp.addr).discover(t.Context())
	if err != nil || len(got) != 0 {
		t.Errorf("discover() = %+v, %v; want nothing", got, err)
	}
}

func TestDiscoverIgnoresForeignLocation(t *testing.T) {
	ssdp := newFakeSSDP(t, map[string][]string{
		WebOSST: {reply(WebOSST, "WebOS/1.5", "http://10.9.9.9/desc.xml")},
	})
	got, err := testFinder(ssdp.addr).discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Location != "" || got[0].Name != "" || got[0].MAC == "" {
		t.Errorf("discover() = %+v; want the TV without its description", got)
	}
}

// TestDescribeDoesNotFollowRedirects: parseReply checks that LOCATION is on the TV's own IP, so a redirect from
// there must not lead describe to another server.
func TestDescribeDoesNotFollowRedirects(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusPermanentRedirect} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			var hits atomic.Int32
			elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				_, _ = w.Write([]byte(descXML))
			}))
			t.Cleanup(elsewhere.Close)
			redirect := httptest.NewServer(http.RedirectHandler(elsewhere.URL+"/desc.xml", code))
			t.Cleanup(redirect.Close)
			ssdp := newFakeSSDP(t, map[string][]string{
				WebOSST: {reply(WebOSST, "WebOS/1.5", redirect.URL+"/desc.xml")},
			})
			got, err := testFinder(ssdp.addr).discover(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Name != "" || got[0].Model != "" || got[0].MAC == "" {
				t.Errorf("discover() = %+v; want the TV without its description", got)
			}
			if n := hits.Load(); n != 0 {
				t.Errorf("describe followed the redirect: the other server got %d requests", n)
			}
		})
	}
}

func TestProbe(t *testing.T) {
	loc := descServer(t)
	ssdp := newFakeSSDP(t, map[string][]string{
		WebOSST: {reply(WebOSST, "WebOS/1.5", loc)},
	})
	f := testFinder(ssdp.addr)
	got, err := f.probe(t.Context(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "127.0.0.1" || got.Model != "49UJ634V-ZD" || got.MAC != "20:3d:bd:38:e1:c8" {
		t.Errorf("probe() = %+v", got)
	}
	if _, err := f.probe(t.Context(), "tv.lan"); err == nil {
		t.Error("probe(hostname) returned no error")
	}
}

func TestProbeNoAnswer(t *testing.T) {
	ssdp := newFakeSSDP(t, nil)
	_, err := testFinder(ssdp.addr).probe(t.Context(), "127.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "no webOS TV") {
		t.Errorf("probe() = %v, want no TV", err)
	}
}

func TestSearchStopsWithContext(t *testing.T) {
	ssdp := newFakeSSDP(t, nil)
	f := testFinder(ssdp.addr)
	f.wait = time.Hour
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := f.search(ctx, ssdp.addr, WebOSST, nil); err != nil {
		t.Errorf("search() = %v; a deadline ends the round without an error", err)
	}
}

// hangUntilDone stands for a lookup that never finishes on its own: it returns only when ctx is done.
func hangUntilDone(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestFillConcurrentAndBounded: lookups that hang hold up neither the other devices nor the other lookup of the
// same device, and fill returns once fillWait is over, with every device in the order found.
func TestFillConcurrentAndBounded(t *testing.T) {
	f := testFinder("127.0.0.1:1")
	f.fillWait = 100 * time.Millisecond
	hangDesc := map[string]bool{"http://192.0.2.1/d.xml": true, "http://192.0.2.4/d.xml": true}
	hangMAC := map[string]bool{"192.0.2.3": true, "192.0.2.4": true}
	// The quick lookups fail once ctx is done, as real ones do, so a lookup started after the deadline gets nothing.
	f.describe = func(ctx context.Context, location string) (description, error) {
		if hangDesc[location] {
			return description{}, hangUntilDone(ctx)
		}
		if err := ctx.Err(); err != nil {
			return description{}, err
		}
		return description{Name: "TV " + location, Model: "M"}, nil
	}
	f.lookupMAC = func(ctx context.Context, ip string) (string, error) {
		if hangMAC[ip] {
			return "", hangUntilDone(ctx)
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "mac " + ip, nil
	}
	var found []Device
	for i := range 4 {
		host := fmt.Sprintf("192.0.2.%d", i+1)
		found = append(found, Device{Host: host, Location: "http://" + host + "/d.xml"})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second) // a safety net if fill ignored fillWait
	defer cancel()
	start := time.Now()
	got := f.fill(ctx, found)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("fill took %v, want about fillWait (%v)", elapsed, f.fillWait)
	}
	want := []Device{
		{Host: "192.0.2.1", Location: "http://192.0.2.1/d.xml", MAC: "mac 192.0.2.1"},
		{Host: "192.0.2.2", Location: "http://192.0.2.2/d.xml", Name: "TV http://192.0.2.2/d.xml", Model: "M", MAC: "mac 192.0.2.2"},
		{Host: "192.0.2.3", Location: "http://192.0.2.3/d.xml", Name: "TV http://192.0.2.3/d.xml", Model: "M"},
		{Host: "192.0.2.4", Location: "http://192.0.2.4/d.xml"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fill() = %+v\nwant %+v", got, want)
	}
}

// TestDiscoverDoesNotWaitForHangingLookups: discover gives up on the lookups after fillWait and still returns the TV.
func TestDiscoverDoesNotWaitForHangingLookups(t *testing.T) {
	ssdp := newFakeSSDP(t, map[string][]string{
		WebOSST: {reply(WebOSST, "WebOS/1.5", "http://127.0.0.1:1/desc.xml")},
	})
	f := testFinder(ssdp.addr)
	f.fillWait = 100 * time.Millisecond
	f.describe = func(ctx context.Context, _ string) (description, error) { return description{}, hangUntilDone(ctx) }
	f.lookupMAC = func(ctx context.Context, _ string) (string, error) { return "", hangUntilDone(ctx) }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second) // a safety net if fill ignored fillWait
	defer cancel()
	start := time.Now()
	got, err := f.discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed, bound := time.Since(start), f.wait+f.fillWait+2*time.Second; elapsed > bound {
		t.Errorf("discover took %v, want under %v", elapsed, bound)
	}
	if len(got) != 1 || got[0].Host != "127.0.0.1" || got[0].Name != "" || got[0].MAC != "" {
		t.Errorf("discover() = %+v; want the TV as the search saw it", got)
	}
}

func TestMulticastIP(t *testing.T) {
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
		lo     = addr("127.0.0.1/8", net.FlagUp|net.FlagLoopback|net.FlagMulticast|net.FlagRunning)
		wifi   = addr("192.168.68.10/22", lanFlags)
		eth    = addr("10.0.0.5/24", lanFlags)
		vpn    = addr("10.8.0.2/32", tunFlags)
		down   = addr("192.168.1.5/24", net.FlagBroadcast|net.FlagMulticast)
		public = addr("203.0.113.7/24", lanFlags)
	)
	tests := []struct {
		name        string
		addrs       []ifaceAddr
		route, near string
		want        string // "" for none
	}{
		{"default route on the LAN", []ifaceAddr{lo, wifi}, "192.168.68.10", "", "192.168.68.10"},
		{"a VPN holds the default route: the private LAN wins", []ifaceAddr{lo, vpn, wifi}, "10.8.0.2", "", "192.168.68.10"},
		{"the TV's subnet wins over the default route", []ifaceAddr{lo, eth, wifi}, "10.0.0.5", "192.168.68.66", "192.168.68.10"},
		{"the TV's subnet wins over a VPN", []ifaceAddr{lo, vpn, eth, wifi}, "10.8.0.2", "192.168.68.66", "192.168.68.10"},
		{"a TV on no local subnet: the default route", []ifaceAddr{lo, eth, wifi}, "10.0.0.5", "172.16.5.5", "10.0.0.5"},
		{"no default route: a private LAN address", []ifaceAddr{lo, down, wifi}, "", "", "192.168.68.10"},
		{"a VPN and no LAN: the tunnel after all", []ifaceAddr{lo, vpn}, "10.8.0.2", "", "10.8.0.2"},
		{"no interface list: the default route", nil, "192.168.68.10", "", "192.168.68.10"},
		{"loopback, down and public interfaces are not a private LAN", []ifaceAddr{lo, down, public}, "", "", ""},
		{"a TV on a down interface's subnet", []ifaceAddr{lo, down, eth}, "", "192.168.1.66", "10.0.0.5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := multicastIP(tt.addrs, net.ParseIP(tt.route).To4(), net.ParseIP(tt.near).To4())
			if (got == nil) != (tt.want == "") || (got != nil && got.String() != tt.want) {
				t.Errorf("multicastIP() = %v, want %q", got, tt.want)
			}
		})
	}
}

func TestParseBSDARP(t *testing.T) {
	ip := net.ParseIP("192.168.68.66")
	tests := []struct {
		out, want string
		ok        bool
	}{
		{"? (192.168.68.66) at 20:3d:bd:38:e1:c8 on en0 ifscope [ethernet]\n", "20:3d:bd:38:e1:c8", true},
		{"? (192.168.68.66) at 0:1a:2:b:e1:c8 on en0 ifscope [ethernet]\n", "00:1a:02:0b:e1:c8", true},
		{"? (192.168.68.66) at (incomplete) on en0 ifscope [ethernet]\n", "", false},
		{"192.168.68.66 (192.168.68.66) -- no entry\n", "", false},
		{"? (192.168.68.6) at 20:3d:bd:38:e1:c8 on en0\n", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		got, err := parseBSDARP(tt.out, ip)
		if tt.ok != (err == nil) || got != tt.want {
			t.Errorf("parseBSDARP(%q) = %q, %v; want %q", tt.out, got, err, tt.want)
		}
		if err != nil && !errors.Is(err, ErrNoMAC) {
			t.Errorf("parseBSDARP(%q) error %v is not ErrNoMAC", tt.out, err)
		}
	}
}

func TestParseProcARP(t *testing.T) {
	const table = `IP address       HW type     Flags       HW address            Mask     Device
192.168.68.1     0x1         0x2         aa:bb:cc:dd:ee:ff     *        wlan0
192.168.68.66    0x1         0x2         20:3d:bd:38:e1:c8     *        wlan0
192.168.68.70    0x1         0x0         00:00:00:00:00:00     *        wlan0
`
	tests := []struct{ ip, want string }{
		{"192.168.68.66", "20:3d:bd:38:e1:c8"},
		{"192.168.68.70", ""},
		{"192.168.68.99", ""},
	}
	for _, tt := range tests {
		got, err := parseProcARP(strings.NewReader(table), net.ParseIP(tt.ip))
		if got != tt.want || (tt.want == "") != errors.Is(err, ErrNoMAC) {
			t.Errorf("parseProcARP(%s) = %q, %v; want %q", tt.ip, got, err, tt.want)
		}
	}
}

func TestMSearch(t *testing.T) {
	got := string(mSearch(ssdpAddr, WebOSST, true))
	want := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\n" +
		"ST: urn:lge-com:service:webos-second-screen:1\r\nUSER-AGENT: homie-tv UPnP/1.1\r\n\r\n"
	if got != want {
		t.Errorf("mSearch() = %q\nwant %q", got, want)
	}
	if strings.Contains(string(mSearch("192.168.68.66:1900", WebOSST, false)), "MX:") {
		t.Error("a unicast M-SEARCH carries MX")
	}
}
