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

	"github.com/devXpro/gpt-tv/internal/wol"
	"github.com/devXpro/gpt-tv/tv"
)

const testMAC = "20:3d:bd:38:e1:c8"

// fakeTV is a fake SSAP server. It answers hello, register and request frames the way a
// webOS 3.x TV does.
type fakeTV struct {
	knownKey  string // a client key the TV accepts without a prompt
	pairKey   string // the key the TV issues when the prompt is accepted
	promptErr string // if set, the prompt is declined with this error instead
	failURI   string // requests to this ssap:// URI get an error reply
	asleep    atomic.Bool

	requests chan message // every request frame, in order
	prompts  atomic.Int32 // how many times the pairing prompt was shown
}

func newFakeTV(t *testing.T) (*fakeTV, string) {
	t.Helper()
	f := &fakeTV{knownKey: "good-key", pairKey: "new-key", requests: make(chan message, 16)}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, strings.TrimPrefix(srv.URL, "http://")
}

func (f *fakeTV) serve(w http.ResponseWriter, r *http.Request) {
	if f.asleep.Load() {
		http.Error(w, "asleep", http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ctx := r.Context()
	for {
		var m message
		if err := wsjson.Read(ctx, ws, &m); err != nil {
			return
		}
		for _, reply := range f.reply(m) {
			if err := wsjson.Write(ctx, ws, reply); err != nil {
				return
			}
		}
	}
}

func (f *fakeTV) reply(m message) []message {
	switch m.Type {
	case "hello":
		// The real TV answers hello without an id.
		return []message{{Type: "hello", Payload: json.RawMessage(
			`{"deviceOS":"webOS","deviceOSVersion":"4.1.0","deviceOSReleaseVersion":"3.9.3","pairingTypes":["PIN","PROMPT","COMBINED"]}`)}}
	case "register":
		var p registerPayload
		if err := json.Unmarshal(m.Payload, &p); err != nil || p.PairingType != "PROMPT" || len(p.Manifest) == 0 {
			return []message{{Type: "error", ID: m.ID, Error: "400 bad register payload"}}
		}
		// An unrelated frame with another id must be skipped by the client.
		noise := message{Type: "response", ID: "other_9", Payload: json.RawMessage(`{}`)}
		if p.ClientKey != "" && p.ClientKey == f.knownKey {
			return []message{noise, {Type: "registered", ID: m.ID, Payload: json.RawMessage(`{"client-key":"` + p.ClientKey + `"}`)}}
		}
		f.prompts.Add(1)
		prompt := message{Type: "response", ID: m.ID, Payload: json.RawMessage(`{"pairingType":"PROMPT","returnValue":true}`)}
		if f.promptErr != "" {
			return []message{prompt, {Type: "error", ID: m.ID, Error: f.promptErr}}
		}
		return []message{prompt, {Type: "registered", ID: m.ID, Payload: json.RawMessage(`{"client-key":"` + f.pairKey + `"}`)}}
	case "request":
		f.requests <- m
		if m.URI == "ssap://"+f.failURI {
			return []message{{Type: "error", ID: m.ID, Error: "401 insufficient permissions", Payload: json.RawMessage(`{}`)}}
		}
		return []message{{Type: "response", ID: m.ID, Payload: json.RawMessage(`{"returnValue":true}`)}}
	}
	return []message{{Type: "error", ID: m.ID, Error: "unknown type"}}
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
		{"192.168.68.66", "192.168.68.66:3000"},
		{"tv.lan", "tv.lan:3000"},
		{"192.168.68.66:3001", "192.168.68.66:3001"},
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
	if err := d.PowerOff(t.Context()); !errors.Is(err, tv.ErrUnreachable) {
		t.Errorf("PowerOff() = %v, want ErrUnreachable", err)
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
	d.wakeAddr = wolListener(t, func() { f.asleep.Store(false) })
	if err := d.PowerOn(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestPowerOnTimeout(t *testing.T) {
	f, addr := newFakeTV(t)
	f.asleep.Store(true)
	packets := make(chan struct{}, 1000)
	d := testTV(addr, "")
	d.wakeAddr = wolListener(t, func() {
		select {
		case packets <- struct{}{}:
		default:
		}
	})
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
