// Package lgwebos controls LG webOS TVs over their local SSAP WebSocket API on port 3000.
//
// Besides the commands it can take a screenshot (see TV.Screenshot).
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
	"strings"
	"sync"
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
	// setPinURI sends the code the TV shows during a pairing with a code.
	setPinURI = "pairing/setPin"
	// netInfoURI lists the MAC address of each network interface; netStatusURI tells which one is connected, with
	// its IP address. Both need READ_NETWORK_STATE.
	netInfoURI   = "com.webos.service.connectionmanager/getinfo"
	netStatusURI = "com.webos.service.connectionmanager/getStatus"
)

var (
	_ tv.TV        = (*TV)(nil)
	_ tv.Pairer    = (*TV)(nil)
	_ tv.PINPairer = (*TV)(nil)
	_ tv.MACReader = (*TV)(nil)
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
	shotTimeout    time.Duration // a whole Screenshot, however many methods it tries
	imageHTTP      *http.Client  // fetches the picture from the TV's own HTTP server
	wakeTimeout    time.Duration
	pairTimeout    time.Duration
	retryEvery     time.Duration
}

// New returns a TV at host (IP or hostname; host:port overrides port 3000). mac is needed
// only by PowerOn, and may hold two addresses, comma-separated (see MAC); key is the client
// key from an earlier Pair, empty if not paired yet.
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
		shotTimeout:    30 * time.Second,
		imageHTTP:      newImageClient(),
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
// limited broadcast and to the directed broadcast of the TV's subnet (see wol.Addrs), for
// every address in mac. The TV must have "Mobile TV On → Turn on via Wi-Fi" enabled.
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
		if err := t.wake(ctx, to); err != nil {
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

// wake sends one round of magic packets: one per address in mac, which holds two, comma-separated, when the TV has a
// wired and a Wi-Fi interface and did not say which one it is on.
func (t *TV) wake(ctx context.Context, to []string) error {
	for mac := range strings.SplitSeq(t.mac, ",") {
		if err := wol.Send(ctx, strings.TrimSpace(mac), to...); err != nil {
			return err
		}
	}
	return nil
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

// StartPINPairing asks the TV to pair with a code instead of the prompt: the TV shows a code on its screen, and the
// session's Submit sends the code the user read off it. A key the TV still knows needs no code: StartPINPairing then
// returns it and no session. The session keeps the connection open until Submit pairs, the TV ends the pairing,
// pairTimeout passes or Close is called.
func (t *TV) StartPINPairing(ctx context.Context) (string, tv.PINSession, error) {
	start, stop := context.WithTimeout(ctx, t.commandTimeout)
	defer stop()
	c, err := dial(start, t.addr)
	if err != nil {
		return "", nil, err
	}
	id, err := c.send(start, "register", "", registerPayload{
		PairingType: "PIN",
		ClientKey:   t.key,
		Manifest:    json.RawMessage(manifest),
	})
	if err != nil {
		c.close()
		return "", nil, err
	}
	// The session outlives the call that starts it: its own deadline, not ctx, ends it.
	life, cancel := context.WithTimeout(context.Background(), t.pairTimeout)
	s := &pinSession{c: c, registerID: id, timeout: t.commandTimeout, frames: make(chan message, 8), cancel: cancel}
	go s.read(life)
	for {
		m, err := s.next(start)
		if err != nil {
			s.Close()
			return "", nil, err
		}
		if m.ID != id {
			continue
		}
		switch m.Type {
		case "registered":
			s.Close()
			key, err := registeredKey(m, t.key)
			return key, nil, err
		case "response":
			var p struct {
				PairingType string `json:"pairingType"`
			}
			if err := json.Unmarshal(m.Payload, &p); err == nil && p.PairingType == "PROMPT" {
				s.Close()
				return "", nil, errors.New("lgwebos: the TV shows its OK prompt instead of a code")
			}
			return "", s, nil // the code is on the screen
		case "error":
			s.Close()
			return "", nil, fmt.Errorf("lgwebos: pairing with a code refused: %s", m.Error)
		default:
			s.Close()
			return "", nil, fmt.Errorf("lgwebos: unexpected %q reply to register", m.Type)
		}
	}
}

// pinSession is a pairing with a code in progress: the registration waits on its connection until the code arrives.
type pinSession struct {
	c          *conn
	registerID string
	timeout    time.Duration // for one Submit
	frames     chan message  // what the TV sends, read all the time so the connection stays served
	cancel     context.CancelFunc

	mu   sync.Mutex // one Submit at a time
	once sync.Once  // for Close
}

// read passes every frame on until the connection or the session ends, then hangs up.
func (s *pinSession) read(ctx context.Context) {
	defer s.Close()
	defer close(s.frames)
	for {
		var m message
		if err := wsjson.Read(ctx, s.c.ws, &m); err != nil {
			return
		}
		select {
		case s.frames <- m:
		case <-ctx.Done():
			return
		}
	}
}

// next returns the next frame from the TV.
func (s *pinSession) next(ctx context.Context) (message, error) {
	select {
	case m, ok := <-s.frames:
		if !ok {
			return message{}, fmt.Errorf("lgwebos: the connection is closed: %w", tv.ErrPairingEnded)
		}
		return m, nil
	case <-ctx.Done():
		return message{}, fmt.Errorf("lgwebos: no answer from the TV: %w", ctx.Err())
	}
}

// Submit sends the code and returns the key the TV issues for it. A code the TV turns down is tv.ErrWrongPIN, and the
// session goes on; when the TV ends the pairing instead, the error is tv.ErrPairingEnded.
func (s *pinSession) Submit(ctx context.Context, pin string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	id, err := s.c.send(ctx, "request", "ssap://"+setPinURI, map[string]string{"pin": pin})
	if err != nil {
		return "", fmt.Errorf("%w (%w)", err, tv.ErrPairingEnded)
	}
	for {
		m, err := s.next(ctx)
		if err != nil {
			return "", err
		}
		switch {
		case m.ID == s.registerID && m.Type == "registered":
			s.Close()
			return registeredKey(m, "")
		case m.ID == s.registerID && m.Type == "error":
			s.Close()
			return "", fmt.Errorf("lgwebos: %w: %s", tv.ErrPairingEnded, m.Error)
		case m.ID == id && m.Type == "error":
			return "", fmt.Errorf("lgwebos: %w: %s", tv.ErrWrongPIN, m.Error)
		case m.ID == id && m.Type == "response":
			var r struct {
				ReturnValue bool `json:"returnValue"`
			}
			if err := json.Unmarshal(m.Payload, &r); err != nil || !r.ReturnValue {
				return "", fmt.Errorf("lgwebos: %w: %s", tv.ErrWrongPIN, m.Payload)
			}
			// Accepted: the key comes as "registered" on the registration.
		}
	}
}

// Close ends the session and hangs up.
func (s *pinSession) Close() {
	s.once.Do(func() {
		s.cancel()
		s.c.close()
	})
}

// registeredKey is the client key of a "registered" reply; key is the one the client sent, which the TV may confirm
// without repeating it.
func registeredKey(m message, key string) (string, error) {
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
}

// netInfo is the reply of connectionmanager/getinfo: the MAC address of each interface the TV has.
type netInfo struct {
	Wired struct {
		MAC string `json:"macAddress"`
	} `json:"wiredInfo"`
	WiFi struct {
		MAC string `json:"macAddress"`
	} `json:"wifiInfo"`
}

// netStatus is the part of connectionmanager/getStatus that tells which interface is up.
type netStatus struct {
	Wired netLink `json:"wired"`
	WiFi  netLink `json:"wifi"`
}

type netLink struct {
	State string `json:"state"` // "connected" or "disconnected"
	IP    string `json:"ipAddress"`
}

// MAC asks the paired TV for the MAC address Wake-on-LAN must use: the one of the interface it is on. A TV with a
// wired and a Wi-Fi interface that does not say which one it is on (webOS 3.5 has no getStatus over SSAP) gets both,
// comma-separated: PowerOn wakes both, and the one not in use ignores its packet.
func (t *TV) MAC(ctx context.Context) (string, error) {
	if t.key == "" {
		return "", fmt.Errorf("lgwebos: %w", tv.ErrNotPaired)
	}
	ctx, cancel := context.WithTimeout(ctx, t.commandTimeout)
	defer cancel()
	c, err := dial(ctx, t.addr)
	if err != nil {
		return "", err
	}
	defer c.close()
	if _, err := c.register(ctx, t.key, false); err != nil {
		return "", err
	}
	raw, err := c.request(ctx, netInfoURI, nil)
	if err != nil {
		return "", err
	}
	var info netInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return "", fmt.Errorf("lgwebos: %s reply: %w", netInfoURI, err)
	}
	var st *netStatus
	if raw, err := c.request(ctx, netStatusURI, nil); err == nil {
		var s netStatus
		if json.Unmarshal(raw, &s) == nil {
			st = &s
		}
	}
	host, _, _ := net.SplitHostPort(t.addr) // New always joins a port
	return pickMAC(info, st, host)
}

// pickMAC chooses between the wired and the Wi-Fi address: the interface that has the TV's IP address, else the only
// connected one, else the only one the TV has, else both (wired first). st is nil when the TV did not say which
// interface is up.
func pickMAC(info netInfo, st *netStatus, host string) (string, error) {
	wired, wifi := cleanMAC(info.Wired.MAC), cleanMAC(info.WiFi.MAC)
	if st != nil {
		switch {
		case wired != "" && st.Wired.IP != "" && st.Wired.IP == host:
			return wired, nil
		case wifi != "" && st.WiFi.IP != "" && st.WiFi.IP == host:
			return wifi, nil
		}
		wiredUp, wifiUp := st.Wired.State == "connected", st.WiFi.State == "connected"
		switch {
		case wiredUp && !wifiUp && wired != "":
			return wired, nil
		case wifiUp && !wiredUp && wifi != "":
			return wifi, nil
		}
	}
	switch {
	case wired != "" && wifi == "":
		return wired, nil
	case wifi != "" && wired == "":
		return wifi, nil
	case wired == "":
		return "", errors.New("lgwebos: the TV reported no MAC address")
	}
	return wired + "," + wifi, nil
}

// cleanMAC returns s as six lower-case two-digit octets, or "" unless it is a usable Ethernet address.
func cleanMAC(s string) string {
	hw, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil || len(hw) != 6 || hw.String() == "00:00:00:00:00:00" || hw.String() == "ff:ff:ff:ff:ff:ff" {
		return ""
	}
	return hw.String()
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
			return registeredKey(m, key)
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
		return nil, &requestError{msg: fmt.Sprintf("lgwebos: %s: %s", uri, m.Error), text: m.Error}
	}
	var r struct {
		ReturnValue bool `json:"returnValue"`
	}
	if err := json.Unmarshal(m.Payload, &r); err != nil {
		return nil, fmt.Errorf("lgwebos: %s reply: %w", uri, err)
	}
	if !r.ReturnValue {
		return nil, &requestError{msg: fmt.Sprintf("lgwebos: %s failed: %s", uri, m.Payload), text: string(m.Payload)}
	}
	return m.Payload, nil
}

// requestError is a request the TV turned down: an "error" frame (text is its error, e.g. "401 insufficient
// permissions") or a reply with returnValue false (text is its payload).
type requestError struct {
	msg  string
	text string
}

func (e *requestError) Error() string { return e.msg }
