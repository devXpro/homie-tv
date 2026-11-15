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
	"strings"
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
	if _, err := f.search(ctx, ssdp.addr, WebOSST); err != nil {
		t.Errorf("search() = %v; a deadline ends the round without an error", err)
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
		"ST: urn:lge-com:service:webos-second-screen:1\r\nUSER-AGENT: gpt-tv UPnP/1.1\r\n\r\n"
	if got != want {
		t.Errorf("mSearch() = %q\nwant %q", got, want)
	}
	if strings.Contains(string(mSearch("192.168.68.66:1900", WebOSST, false)), "MX:") {
		t.Error("a unicast M-SEARCH carries MX")
	}
}
