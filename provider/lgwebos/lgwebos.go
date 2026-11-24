// Package lgwebos controls LG webOS TVs over their local SSAP WebSocket API on port 3000.
//
// Tested on webOS 3.x (2017 UJ series). Newer firmware moved to wss:// on port 3001
// and may reject the signed manifest; neither case is handled yet.
package lgwebos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/devXpro/homie-tv/internal/wol"
	"github.com/devXpro/homie-tv/tv"
)

const (
	ssapPort  = "3000"
	liveTVApp = "com.webos.app.livetv"
	// powerStateURI reports the power state, e.g. "Active" or "Active Standby"; it needs a registered connection.
	powerStateURI = "com.webos.service.tvpower/power/getPowerState"
)

var (
	_ tv.TV     = (*TV)(nil)
	_ tv.Pairer = (*TV)(nil)
)

// TV is one LG webOS television. Every call opens its own connection, so a TV is safe
// for concurrent use.
type TV struct {
	addr string // host:port of the SSAP WebSocket
	mac  string
	key  string

	wakeTo         func(host string) []string // where the WoL packets for host go
	probeTimeout   time.Duration              // one "is it awake" check: Hello, IsOn, each attempt while PowerOn waits
	commandTimeout time.Duration
	wakeTimeout    time.Duration
	pairTimeout    time.Duration
	retryEvery     time.Duration
}

// New returns a TV at host (IP or hostname; host:port overrides port 3000). mac is needed
// only by PowerOn; key is the client key from an earlier Pair, empty if not paired yet.
func New(host, mac, key string) *TV {
	addr := host
	if _, _, err := net.SplitHostPort(host); err != nil {
		addr = net.JoinHostPort(host, ssapPort)
	}
	return &TV{
		addr:           addr,
		mac:            mac,
		key:            key,
		wakeTo:         wol.Addrs,
		probeTimeout:   3 * time.Second,
		commandTimeout: 10 * time.Second,
		wakeTimeout:    40 * time.Second,
		pairTimeout:    150 * time.Second,
		retryEvery:     2 * time.Second,
	}
}

// Info is what a TV says about itself in its hello reply.
type Info struct {
	OS           string   `json:"deviceOS"`               // "webOS"
	OSVersion    string   `json:"deviceOSVersion"`        // e.g. "4.1.0"
	Release      string   `json:"deviceOSReleaseVersion"` // the webOS release users see, e.g. "3.9.3"
	PairingTypes []string `json:"pairingTypes"`           // e.g. PIN, PROMPT, COMBINED
}

// Hello checks that the TV is up and returns what it reports about itself. It needs no
// pairing, changes nothing on the TV and gives up after a few seconds.
func (t *TV) Hello(ctx context.Context) (Info, error) {
	ctx, cancel := context.WithTimeout(ctx, t.probeTimeout)
	defer cancel()
	c, err := dial(ctx, t.addr)
	if err != nil {
		return Info{}, err
	}
	defer c.close()
	return c.hello(ctx)
}

// IsOn reports whether the TV is on. A TV that answers hello is on, unless its power service says otherwise: in
// "Active Standby" a webOS TV still answers hello, with its screen and sound off. Asking needs a key the TV knows;
// without one, with a key the TV forgot, or on firmware without the service, the hello answer stands. A forgotten
// key makes the TV show its pairing prompt; IsOn does not wait for it and hangs up at once. IsOn changes nothing on
// the TV and gives up after a few seconds; an error means the TV did not answer hello.
func (t *TV) IsOn(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, t.probeTimeout)
	defer cancel()
	c, err := dial(ctx, t.addr)
	if err != nil {
		return false, err
	}
	defer c.close()
	if _, err := c.hello(ctx); err != nil {
		return false, err
	}
	switch c.powerState(ctx, t.key) {
	case "", "Active", "Screen Off": // "Screen Off" still plays sound
		return true, nil
	default: // "Active Standby", "Suspend", "Power Off", ...
		return false, nil
	}
}

// PowerOn sends Wake-on-LAN packets until the TV answers on the SSAP port. They go to the
// limited broadcast and to the directed broadcast of the TV's subnet (see wol.Addrs).
// The TV must have "Mobile TV On → Turn on via Wi-Fi" enabled.
func (t *TV) PowerOn(ctx context.Context) error {
	if t.mac == "" {
		return errors.New("lgwebos: no MAC address configured, cannot wake the TV")
	}
	ctx, cancel := context.WithTimeout(ctx, t.wakeTimeout)
	defer cancel()
	host, _, _ := net.SplitHostPort(t.addr) // New always joins a port
	to := t.wakeTo(host)
	retry := time.NewTicker(t.retryEvery)
	defer retry.Stop()
	for {
		if err := wol.Send(ctx, t.mac, to...); err != nil {
			// The dial can see the deadline pass before ctx reports it.
			if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
				return t.notAwake(ctx)
			}
			return fmt.Errorf("lgwebos: %w", err)
		}
		if _, err := t.Hello(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return t.notAwake(ctx)
		case <-retry.C:
		}
	}
}

func (t *TV) notAwake(ctx context.Context) error {
	cause := ctx.Err()
	if cause == nil {
		cause = context.DeadlineExceeded
	}
	return fmt.Errorf("lgwebos: TV at %s did not wake up: %w (%w)", t.addr, tv.ErrUnreachable, cause)
}

// PowerOff puts the TV into standby.
func (t *TV) PowerOff(ctx context.Context) error {
	return t.do(ctx, "system/turnOff", nil)
}

// SetVolume sets the volume; the webOS scale is already 0-100.
func (t *TV) SetVolume(ctx context.Context, percent int) error {
	if percent < 0 || percent > 100 {
		return fmt.Errorf("lgwebos: volume %d is outside 0-100", percent)
	}
	return t.do(ctx, "audio/setVolume", map[string]int{"volume": percent})
}

// SetInput switches to an HDMI port, or launches the Live TV app for tv.InputTV:
// webOS has no "TV" entry among its external inputs.
func (t *TV) SetInput(ctx context.Context, in tv.Input) error {
	if in == tv.InputTV {
		return t.do(ctx, "system.launcher/launch", map[string]string{"id": liveTVApp})
	}
	port, ok := in.HDMIPort()
	if !ok {
		return fmt.Errorf("lgwebos: unsupported input %q", in)
	}
	return t.do(ctx, "tv/switchInput", map[string]string{"inputId": "HDMI_" + strconv.Itoa(port)})
}

// Pair registers with the TV and returns the client key. A key the TV still knows is
// confirmed at once; otherwise the TV shows a prompt, and Pair waits until someone
// accepts it with the remote.
func (t *TV) Pair(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, t.pairTimeout)
	defer cancel()
	c, err := dial(ctx, t.addr)
	if err != nil {
		return "", err
	}
	defer c.close()
	return c.register(ctx, t.key, true)
}

// do runs one SSAP request on a fresh, registered connection.
func (t *TV) do(ctx context.Context, uri string, payload any) error {
	if t.key == "" {
		return fmt.Errorf("lgwebos: %w", tv.ErrNotPaired)
	}
	ctx, cancel := context.WithTimeout(ctx, t.commandTimeout)
	defer cancel()
	c, err := dial(ctx, t.addr)
	if err != nil {
		return err
	}
	defer c.close()
	if _, err := c.register(ctx, t.key, false); err != nil {
		return err
	}
	_, err = c.request(ctx, uri, payload)
	return err
}

// message is one SSAP frame in either direction.
type message struct {
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"`
	URI     string          `json:"uri,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   string          `json:"error,omitempty"`
}

type registerPayload struct {
	ForcePairing bool            `json:"forcePairing"`
	PairingType  string          `json:"pairingType"`
	ClientKey    string          `json:"client-key,omitempty"`
	Manifest     json.RawMessage `json:"manifest"`
}

type conn struct {
	ws   *websocket.Conn
	next int
}

// ssapClient makes the WebSocket handshake. It follows no redirect: a 3xx fails the dial instead of taking the
// client, and then its key, to another host. No Timeout: the caller's ctx bounds the handshake. coder/websocket
// copies the client for every dial.
var ssapClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func dial(ctx context.Context, addr string) (*conn, error) {
	// coder/websocket owns the response body: it never needs closing here.
	ws, _, err := websocket.Dial(ctx, "ws://"+addr, &websocket.DialOptions{HTTPClient: ssapClient}) //nolint:bodyclose // see above
	if err != nil {
		return nil, fmt.Errorf("lgwebos: connect to %s: %w (%w)", addr, tv.ErrUnreachable, err)
	}
	ws.SetReadLimit(1 << 20)
	return &conn{ws: ws}, nil
}

func (c *conn) close() { _ = c.ws.CloseNow() }

// send writes a message and returns its id.
func (c *conn) send(ctx context.Context, typ, uri string, payload any) (string, error) {
	if payload == nil {
		payload = struct{}{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("lgwebos: %w", err)
	}
	c.next++
	id := typ + "_" + strconv.Itoa(c.next)
	if err := wsjson.Write(ctx, c.ws, message{Type: typ, ID: id, URI: uri, Payload: raw}); err != nil {
		return "", fmt.Errorf("lgwebos: send %s: %w", typ, err)
	}
	return id, nil
}

// recv returns the next reply to id. Some replies (hello) come without an id, so those
// count as replies too; anything carrying another id is skipped.
func (c *conn) recv(ctx context.Context, id string) (message, error) {
	for {
		var m message
		if err := wsjson.Read(ctx, c.ws, &m); err != nil {
			return message{}, fmt.Errorf("lgwebos: read: %w", err)
		}
		if m.ID == id || m.ID == "" {
			return m, nil
		}
	}
}

// hello says hello and returns what the TV reports about itself.
func (c *conn) hello(ctx context.Context) (Info, error) {
	id, err := c.send(ctx, "hello", "", nil)
	if err != nil {
		return Info{}, err
	}
	m, err := c.recv(ctx, id)
	if err != nil {
		return Info{}, err
	}
	if m.Type != "hello" {
		return Info{}, fmt.Errorf("lgwebos: unexpected %q reply to hello", m.Type)
	}
	var info Info
	if err := json.Unmarshal(m.Payload, &info); err != nil {
		return Info{}, fmt.Errorf("lgwebos: hello reply: %w", err)
	}
	return info, nil
}

// powerState registers with key and returns the TV's power state, e.g. "Active" or "Active Standby". It returns ""
// when the TV cannot say: there is no key, the TV does not know the key (register does not wait for the prompt the
// TV then shows), or the firmware lacks the service.
func (c *conn) powerState(ctx context.Context, key string) string {
	if key == "" {
		return ""
	}
	if _, err := c.register(ctx, key, false); err != nil {
		return ""
	}
	raw, err := c.request(ctx, powerStateURI, nil)
	if err != nil {
		return ""
	}
	var p struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return ""
	}
	return p.State
}

// register identifies the client by key and returns the key the TV confirmed. When the
// TV shows its pairing prompt, register waits for the answer if prompt is set, and
// returns tv.ErrNotPaired otherwise.
func (c *conn) register(ctx context.Context, key string, prompt bool) (string, error) {
	id, err := c.send(ctx, "register", "", registerPayload{
		PairingType: "PROMPT",
		ClientKey:   key,
		Manifest:    json.RawMessage(manifest),
	})
	if err != nil {
		return "", err
	}
	for {
		m, err := c.recv(ctx, id)
		if err != nil {
			return "", err
		}
		switch m.Type {
		case "registered":
			var p struct {
				Key string `json:"client-key"`
			}
			if err := json.Unmarshal(m.Payload, &p); err != nil {
				return "", fmt.Errorf("lgwebos: registered reply: %w", err)
			}
			if p.Key == "" {
				p.Key = key
			}
			if p.Key == "" {
				return "", errors.New("lgwebos: the TV registered the client but sent no client key")
			}
			return p.Key, nil
		case "response":
			// The TV is showing the pairing prompt.
			if !prompt {
				return "", fmt.Errorf("lgwebos: the TV does not know the stored key: %w", tv.ErrNotPaired)
			}
		case "error":
			return "", fmt.Errorf("lgwebos: registration refused: %s", m.Error)
		default:
			return "", fmt.Errorf("lgwebos: unexpected %q reply to register", m.Type)
		}
	}
}

// request sends one SSAP request, checks its returnValue and returns the reply payload.
func (c *conn) request(ctx context.Context, uri string, payload any) (json.RawMessage, error) {
	id, err := c.send(ctx, "request", "ssap://"+uri, payload)
	if err != nil {
		return nil, err
	}
	m, err := c.recv(ctx, id)
	if err != nil {
		return nil, err
	}
	if m.Type == "error" {
		return nil, fmt.Errorf("lgwebos: %s: %s", uri, m.Error)
	}
	var r struct {
		ReturnValue bool `json:"returnValue"`
	}
	if err := json.Unmarshal(m.Payload, &r); err != nil {
		return nil, fmt.Errorf("lgwebos: %s reply: %w", uri, err)
	}
	if !r.ReturnValue {
		return nil, fmt.Errorf("lgwebos: %s failed: %s", uri, m.Payload)
	}
	return m.Payload, nil
}
