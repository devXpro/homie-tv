package lgwebos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/devXpro/homie-tv/internal/wol"
	"github.com/devXpro/homie-tv/tv"
)

const testMAC = "02:00:00:00:00:01"

// fakeTV is a fake SSAP server. It answers hello, register and request frames the way a
// webOS 3.x TV does.
type fakeTV struct {
	knownKey   string // a client key the TV accepts without a prompt
	pairKey    string // the key the TV issues when the prompt is accepted
	promptErr  string // if set, the prompt is declined with this error instead
	holdPrompt bool   // if set, the prompt stays up: nobody accepts or declines it
	failURI    string // requests to this ssap:// URI get an error reply
	power      string // the getPowerState reply payload; empty: the firmware has no such service
	asleep     atomic.Bool

	// Pairing with a code.
	pin             string // the code the TV shows
	wrongPINEnds    bool   // a wrong code ends the pairing (an error on the registration) instead of a retry
	registeredFirst bool   // "registered" comes before the reply to setPin
	pinAsPrompt     bool   // the TV shows its OK prompt even when a code is asked for
	// The connection manager's getinfo and getStatus reply payloads; empty: an error reply.
	netInfo, netStatus string

	// Screenshots (tv/executeOneShot): the picture each capture method yields, by method; a method without one is
	// answered with returnValue false. captureErr, if set, is the error every capture request gets; rejectSize
	// makes a request with a size fail with CAPTURE_ERROR_03, needSize one without. imageBase, if set, is where
	// the imageUri points instead of a made-up host on the fake's port; shotRedirect makes the picture server
	// redirect there.
	pictures     map[string][]byte
	captureErr   string
	rejectSize   bool
	needSize     bool
	imageBase    string
	shotRedirect string
	addr         string

	hits     atomic.Int32  // HTTP requests, WebSocket handshakes included
	requests chan message  // every request frame, in order
	prompts  atomic.Int32  // how many times the pairing prompt was shown
	codes    atomic.Int32  // how many times a pairing code was shown
	hangups  chan struct{} // one per WebSocket connection the client closed
}

// connState is what the fake remembers about one connection.
type connState struct {
	pinRegister string // the id of the registration that waits for a code
}

func newFakeTV(t *testing.T) (*fakeTV, string) {
	t.Helper()
	f := &fakeTV{
		knownKey: "good-key", pairKey: "new-key", pin: "12345678",
		requests: make(chan message, 16), hangups: make(chan struct{}, 16),
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.addr = strings.TrimPrefix(srv.URL, "http://")
	return f, f.addr
}

func (f *fakeTV) serve(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	if method, ok := strings.CutPrefix(r.URL.Path, "/shot/"); ok {
		f.servePicture(w, r, method)
		return
	}
	if f.asleep.Load() {
		http.Error(w, "asleep", http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	defer func() {
		select {
		case f.hangups <- struct{}{}:
		default:
		}
	}()
	ctx := r.Context()
	var st connState
	for {
		var m message
		if err := wsjson.Read(ctx, ws, &m); err != nil {
			return
		}
		for _, reply := range f.reply(m, &st) {
			if err := wsjson.Write(ctx, ws, reply); err != nil {
				return
			}
		}
	}
}

// servePicture is the TV's picture server.
func (f *fakeTV) servePicture(w http.ResponseWriter, r *http.Request, method string) {
	if f.shotRedirect != "" {
		http.Redirect(w, r, f.shotRedirect, http.StatusFound)
		return
	}
	pic, ok := f.pictures[method]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(pic)
}

// capture answers a tv/executeOneShot request.
func (f *fakeTV) capture(m message) message {
	var p capturePayload
	_ = json.Unmarshal(m.Payload, &p)
	text := func(s string) message {
		return message{Type: "response", ID: m.ID, Payload: json.RawMessage(`{"returnValue":false,"errorText":"` + s + `"}`)}
	}
	switch {
	case f.captureErr != "":
		return message{Type: "error", ID: m.ID, Error: f.captureErr, Payload: json.RawMessage(`{}`)}
	case f.rejectSize && p.Width != 0, f.needSize && p.Width == 0:
		return text("CAPTURE_ERROR_03: Specified size is out of range")
	}
	if _, ok := f.pictures[p.Method]; !ok {
		return text("CAPTURE_ERROR_01: method " + p.Method + " is not supported")
	}
	base := f.imageBase
	if base == "" {
		base = "http://tv.invalid:" + f.addr[strings.LastIndex(f.addr, ":")+1:]
	}
	return message{Type: "response", ID: m.ID, Payload: json.RawMessage(
		`{"returnValue":true,"imageUri":"` + base + `/shot/` + p.Method + `"}`)}
}

func (f *fakeTV) reply(m message, st *connState) []message {
	switch m.Type {
	case "hello":
		// The real TV answers hello without an id.
		return []message{{Type: "hello", Payload: json.RawMessage(
			`{"deviceOS":"webOS","deviceOSVersion":"4.1.0","deviceOSReleaseVersion":"3.9.3","pairingTypes":["PIN","PROMPT","COMBINED"]}`)}}
	case "register":
		var p registerPayload
		if err := json.Unmarshal(m.Payload, &p); err != nil || (p.PairingType != "PROMPT" && p.PairingType != "PIN") ||
			len(p.Manifest) == 0 {
			return []message{{Type: "error", ID: m.ID, Error: "400 bad register payload"}}
		}
		// An unrelated frame with another id must be skipped by the client.
		noise := message{Type: "response", ID: "other_9", Payload: json.RawMessage(`{}`)}
		if p.ClientKey != "" && p.ClientKey == f.knownKey {
			return []message{noise, {Type: "registered", ID: m.ID, Payload: json.RawMessage(`{"client-key":"` + p.ClientKey + `"}`)}}
		}
		if p.PairingType == "PIN" && !f.pinAsPrompt {
			f.codes.Add(1)
			st.pinRegister = m.ID
			return []message{noise, {Type: "response", ID: m.ID, Payload: json.RawMessage(`{"pairingType":"PIN","returnValue":true}`)}}
		}
		f.prompts.Add(1)
		prompt := message{Type: "response", ID: m.ID, Payload: json.RawMessage(`{"pairingType":"PROMPT","returnValue":true}`)}
		switch {
		case f.holdPrompt:
			return []message{prompt}
		case f.promptErr != "":
			return []message{prompt, {Type: "error", ID: m.ID, Error: f.promptErr}}
		}
		return []message{prompt, {Type: "registered", ID: m.ID, Payload: json.RawMessage(`{"client-key":"` + f.pairKey + `"}`)}}
	case "request":
		f.requests <- m
		switch m.URI {
		case "ssap://" + f.failURI:
			return []message{{Type: "error", ID: m.ID, Error: "401 insufficient permissions", Payload: json.RawMessage(`{}`)}}
		case "ssap://" + setPinURI:
			return f.setPin(m, st)
		case "ssap://" + captureURI:
			return []message{f.capture(m)}
		case "ssap://" + netInfoURI, "ssap://" + netStatusURI:
			payload := f.netInfo
			if m.URI == "ssap://"+netStatusURI {
				payload = f.netStatus
			}
			if payload == "" {
				return []message{{Type: "error", ID: m.ID, Error: "404 no such service or method", Payload: json.RawMessage(`{}`)}}
			}
			return []message{{Type: "response", ID: m.ID, Payload: json.RawMessage(payload)}}
		case "ssap://" + powerStateURI:
			if f.power == "" {
				return []message{{Type: "error", ID: m.ID, Error: "404 no such service or method", Payload: json.RawMessage(`{}`)}}
			}
			return []message{{Type: "response", ID: m.ID, Payload: json.RawMessage(f.power)}}
		}
		return []message{{Type: "response", ID: m.ID, Payload: json.RawMessage(`{"returnValue":true}`)}}
	}
	return []message{{Type: "error", ID: m.ID, Error: "unknown type"}}
}

// setPin answers a code: the right one registers the waiting client, a wrong one is turned down or ends the pairing.
func (f *fakeTV) setPin(m message, st *connState) []message {
	if st.pinRegister == "" {
		return []message{{Type: "error", ID: m.ID, Error: "500 no pairing in progress", Payload: json.RawMessage(`{}`)}}
	}
	var p struct {
		Pin string `json:"pin"`
	}
	_ = json.Unmarshal(m.Payload, &p)
	if p.Pin != f.pin {
		if f.wrongPINEnds {
			reg := st.pinRegister
			st.pinRegister = ""
			return []message{{Type: "error", ID: reg, Error: "409 pairing failed"}}
		}
		return []message{{Type: "response", ID: m.ID, Payload: json.RawMessage(`{"returnValue":false,"errorText":"wrong pin"}`)}}
	}
	ok := message{Type: "response", ID: m.ID, Payload: json.RawMessage(`{"returnValue":true}`)}
	registered := message{Type: "registered", ID: st.pinRegister, Payload: json.RawMessage(`{"client-key":"` + f.pairKey + `"}`)}
	st.pinRegister = ""
	if f.registeredFirst {
		return []message{registered, ok}
	}
	return []message{ok, registered}
}

func testTV(addr, key string) *TV {
	t := New(addr, testMAC, key)
	t.commandTimeout = 5 * time.Second
	t.pairTimeout = 5 * time.Second
	t.retryEvery = 10 * time.Millisecond
	return t
}

func TestNewAddr(t *testing.T) {
	tests := []struct{ host, want string }{
		{"192.0.2.66", "192.0.2.66:3000"},
		{"tv.lan", "tv.lan:3000"},
		{"192.0.2.66:3001", "192.0.2.66:3001"},
	}
	for _, tt := range tests {
		if got := New(tt.host, "", "").addr; got != tt.want {
			t.Errorf("New(%q).addr = %q, want %q", tt.host, got, tt.want)
		}
	}
}

func TestCommands(t *testing.T) {
	tests := []struct {
		name    string
		run     func(context.Context, *TV) error
		uri     string
		payload string
	}{
		{"power off", func(ctx context.Context, t *TV) error { return t.PowerOff(ctx) }, "ssap://system/turnOff", `{}`},
		{"volume", func(ctx context.Context, t *TV) error { return t.SetVolume(ctx, 25) }, "ssap://audio/setVolume", `{"volume":25}`},
		{"volume zero", func(ctx context.Context, t *TV) error { return t.SetVolume(ctx, 0) }, "ssap://audio/setVolume", `{"volume":0}`},
		{"hdmi2", func(ctx context.Context, t *TV) error { return t.SetInput(ctx, tv.HDMI(2)) }, "ssap://tv/switchInput", `{"inputId":"HDMI_2"}`},
		{"live tv", func(ctx context.Context, t *TV) error { return t.SetInput(ctx, tv.InputTV) }, "ssap://system.launcher/launch", `{"id":"com.webos.app.livetv"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, addr := newFakeTV(t)
			if err := tt.run(t.Context(), testTV(addr, "good-key")); err != nil {
				t.Fatal(err)
			}
			got := <-f.requests
			if got.URI != tt.uri || string(got.Payload) != tt.payload {
				t.Errorf("request %s %s, want %s %s", got.URI, got.Payload, tt.uri, tt.payload)
			}
			if n := f.prompts.Load(); n != 0 {
				t.Errorf("a known key showed the pairing prompt %d times", n)
			}
		})
	}
}

func TestBadArgumentsDoNotDial(t *testing.T) {
	f, addr := newFakeTV(t)
	d := testTV(addr, "good-key")
	for _, p := range []int{-1, 101} {
		if err := d.SetVolume(t.Context(), p); err == nil {
			t.Errorf("SetVolume(%d) returned no error", p)
		}
	}
	if err := d.SetInput(t.Context(), "usb"); err == nil {
		t.Error("SetInput(usb) returned no error")
	}
	if len(f.requests) != 0 {
		t.Error("an invalid argument reached the TV")
	}
}

func TestNotPaired(t *testing.T) {
	tests := []struct{ name, key string }{
		{"no key", ""},
		{"stale key", "forgotten-key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, addr := newFakeTV(t)
			err := testTV(addr, tt.key).PowerOff(t.Context())
			if !errors.Is(err, tv.ErrNotPaired) {
				t.Fatalf("PowerOff() = %v, want ErrNotPaired", err)
			}
			if len(f.requests) != 0 {
				t.Error("a request was sent without registration")
			}
		})
	}
}

func TestPair(t *testing.T) {
	tests := []struct {
		name, key, want string
		prompts         int32
	}{
		{"new client", "", "new-key", 1},
		{"stale key", "forgotten-key", "new-key", 1},
		{"known key", "good-key", "good-key", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, addr := newFakeTV(t)
			got, err := testTV(addr, tt.key).Pair(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("Pair() = %q, want %q", got, tt.want)
			}
			if n := f.prompts.Load(); n != tt.prompts {
				t.Errorf("prompt shown %d times, want %d", n, tt.prompts)
			}
		})
	}
}

func TestPairDeclined(t *testing.T) {
	f, addr := newFakeTV(t)
	f.promptErr = "403 User rejected pairing"
	_, err := testTV(addr, "").Pair(t.Context())
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("Pair() = %v, want a rejection", err)
	}
}

func TestRequestError(t *testing.T) {
	f, addr := newFakeTV(t)
	f.failURI = "audio/setVolume"
	err := testTV(addr, "good-key").SetVolume(t.Context(), 10)
	if err == nil || !strings.Contains(err.Error(), "insufficient permissions") {
		t.Fatalf("SetVolume() = %v, want the TV's error", err)
	}
}

func TestHello(t *testing.T) {
	_, addr := newFakeTV(t)
	info, err := testTV(addr, "").Hello(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.OS != "webOS" || info.Release != "3.9.3" || len(info.PairingTypes) != 3 {
		t.Errorf("Hello() = %+v", info)
	}
}

func TestUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens there now

	d := testTV(addr, "good-key")
	if _, err := d.Hello(t.Context()); !errors.Is(err, tv.ErrUnreachable) {
		t.Errorf("Hello() = %v, want ErrUnreachable", err)
	}
	if _, err := d.IsOn(t.Context()); !errors.Is(err, tv.ErrUnreachable) {
		t.Errorf("IsOn() = %v, want ErrUnreachable", err)
	}
	if err := d.PowerOff(t.Context()); !errors.Is(err, tv.ErrUnreachable) {
		t.Errorf("PowerOff() = %v, want ErrUnreachable", err)
	}
}

func TestIsOn(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		power   string // the getPowerState reply; "" for a firmware without it
		failURI string
		want    bool
		asked   bool  // whether getPowerState was requested
		prompts int32 // pairing prompts shown
	}{
		{"paired, active", "good-key", `{"returnValue":true,"state":"Active"}`, "", true, true, 0},
		{"paired, screen off", "good-key", `{"returnValue":true,"state":"Screen Off"}`, "", true, true, 0},
		{"paired, active standby", "good-key", `{"returnValue":true,"state":"Active Standby","processing":"Screen Saver Ready"}`, "", false, true, 0},
		{"paired, suspend", "good-key", `{"returnValue":true,"state":"Suspend"}`, "", false, true, 0},
		{"not paired: hello decides", "", `{"returnValue":true,"state":"Active Standby"}`, "", true, false, 0},
		{"stale key: hello decides", "forgotten-key", `{"returnValue":true,"state":"Active Standby"}`, "", true, false, 1},
		{"no power service: hello decides", "good-key", "", "", true, true, 0},
		{"error reply: hello decides", "good-key", `{"returnValue":true,"state":"Active Standby"}`, powerStateURI, true, true, 0},
		{"returnValue false: hello decides", "good-key", `{"returnValue":false,"errorText":"unsupported"}`, "", true, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, addr := newFakeTV(t)
			f.power, f.failURI = tt.power, tt.failURI
			got, err := testTV(addr, tt.key).IsOn(t.Context())
			if err != nil || got != tt.want {
				t.Errorf("IsOn() = %v, %v; want %v", got, err, tt.want)
			}
			if asked := len(f.requests) > 0; asked != tt.asked {
				t.Errorf("getPowerState asked: %v, want %v", asked, tt.asked)
			}
			if len(f.requests) > 0 {
				if m := <-f.requests; m.URI != "ssap://"+powerStateURI {
					t.Errorf("request %s, want ssap://%s", m.URI, powerStateURI)
				}
			}
			if n := f.prompts.Load(); n != tt.prompts {
				t.Errorf("prompt shown %d times, want %d", n, tt.prompts)
			}
		})
	}
}

// TestIsOnHangsUpOnThePrompt: with a key the TV forgot, the TV shows its pairing prompt. IsOn must not wait for
// anyone to answer it: it hangs up at once, long before its own deadline.
func TestIsOnHangsUpOnThePrompt(t *testing.T) {
	f, addr := newFakeTV(t)
	f.holdPrompt = true
	d := testTV(addr, "forgotten-key")
	d.probeTimeout = time.Hour // only hanging up at once can end the connection in time
	done := make(chan bool, 1)
	go func() {
		on, _ := d.IsOn(t.Context())
		done <- on
	}()
	select {
	case <-f.hangups:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection stayed open while the TV showed its pairing prompt")
	}
	if on := <-done; !on {
		t.Error("IsOn() = false; the TV answered hello, so it is on")
	}
	if n := f.prompts.Load(); n != 1 {
		t.Errorf("prompt shown %d times, want 1", n)
	}
}

// TestNoRedirects: an address that answers the WebSocket handshake with a redirect must not lead the client, and so
// its key, to another server.
func TestNoRedirects(t *testing.T) {
	tests := []struct {
		name string
		run  func(context.Context, *TV) error
	}{
		{"hello", func(ctx context.Context, d *TV) error { _, err := d.Hello(ctx); return err }},
		{"is on", func(ctx context.Context, d *TV) error { _, err := d.IsOn(ctx); return err }},
		{"command", func(ctx context.Context, d *TV) error { return d.PowerOff(ctx) }},
		{"pair", func(ctx context.Context, d *TV) error { _, err := d.Pair(ctx); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, targetAddr := newFakeTV(t)
			redirect := httptest.NewServer(http.RedirectHandler("http://"+targetAddr+"/", http.StatusFound))
			t.Cleanup(redirect.Close)
			err := tt.run(t.Context(), testTV(strings.TrimPrefix(redirect.URL, "http://"), "good-key"))
			if !errors.Is(err, tv.ErrUnreachable) {
				t.Errorf("err = %v, want ErrUnreachable", err)
			}
			if n := target.hits.Load(); n != 0 {
				t.Errorf("the redirect was followed: the other server got %d requests", n)
			}
		})
	}
}

// wolListener receives magic packets on a local UDP port and calls onPacket for each
// valid one.
func wolListener(t *testing.T, onPacket func()) string {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	want, err := wol.Packet(testMAC)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 256)
		for {
			n, _, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if bytes.Equal(buf[:n], want) {
				onPacket()
			}
		}
	}()
	return pc.LocalAddr().String()
}

func TestPowerOnWakes(t *testing.T) {
	f, addr := newFakeTV(t)
	f.asleep.Store(true)
	d := testTV(addr, "")
	listener := wolListener(t, func() { f.asleep.Store(false) })
	var hosts []string
	d.wakeTo = func(host string) []string {
		hosts = append(hosts, host)
		return []string{listener}
	}
	if err := d.PowerOn(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The packets' targets (the directed broadcast of its subnet) are worked out from the TV's host, once per call.
	if host, _, _ := net.SplitHostPort(addr); len(hosts) != 1 || hosts[0] != host {
		t.Errorf("wake targets asked for %v, want [%s]", hosts, host)
	}
}

func TestPowerOnTimeout(t *testing.T) {
	f, addr := newFakeTV(t)
	f.asleep.Store(true)
	packets := make(chan struct{}, 1000)
	d := testTV(addr, "")
	listener := wolListener(t, func() {
		select {
		case packets <- struct{}{}:
		default:
		}
	})
	d.wakeTo = func(string) []string { return []string{listener} }
	d.wakeTimeout = 300 * time.Millisecond
	err := d.PowerOn(t.Context())
	if !errors.Is(err, tv.ErrUnreachable) {
		t.Fatalf("PowerOn() = %v, want ErrUnreachable", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("PowerOn() = %v, want it to wrap the deadline", err)
	}
	// Retrying every 10 ms for 300 ms sends more than one packet.
	timeout := time.After(time.Second)
	for range 2 {
		select {
		case <-packets:
		case <-timeout:
			t.Fatal("PowerOn did not retry the magic packet")
		}
	}
}

func TestPowerOnNoMAC(t *testing.T) {
	if err := New("127.0.0.1", "", "").PowerOn(t.Context()); err == nil {
		t.Error("PowerOn() without a MAC returned no error")
	}
}
