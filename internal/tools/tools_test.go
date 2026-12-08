package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devXpro/homie/pluginkit"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/devXpro/homie-tv/internal/discovery"
	"github.com/devXpro/homie-tv/internal/store"
	"github.com/devXpro/homie-tv/tv"
)

const secretKey = "very-secret-client-key"

// fakeDevice records the commands it gets.
type fakeDevice struct {
	mu      sync.Mutex
	calls   []string
	power   string // what IsOn finds: "on", "standby" (answers with the screen off), or "" (no answer)
	err     error  // returned by every command
	pairKey string // what Pair returns
	pairErr error
	// beforePair, if set, runs at the start of Pair.
	beforePair func(context.Context)
	// Pairing with a code: StartPINPairing fails with startErr, or returns knownKey and no session, or a session that
	// takes code and returns pinKey; endOnWrong makes a wrong code end it.
	startErr     error
	knownKey     string
	code, pinKey string
	endOnWrong   bool
	sessions     []*fakeSession
	mac          string        // what MAC reports; "" makes it fail
	shot         tv.Screenshot // what Screenshot returns, unless err is set
}

func (d *fakeDevice) Screenshot(context.Context) (tv.Screenshot, error) {
	if err := d.record("screenshot"); err != nil {
		return tv.Screenshot{}, err
	}
	return d.shot, nil
}

func (d *fakeDevice) StartPINPairing(context.Context) (string, tv.PINSession, error) {
	_ = d.record("pair code")
	switch {
	case d.startErr != nil:
		return "", nil, d.startErr
	case d.knownKey != "":
		return d.knownKey, nil, nil
	}
	s := &fakeSession{code: d.code, key: d.pinKey, endOnWrong: d.endOnWrong}
	d.mu.Lock()
	d.sessions = append(d.sessions, s)
	d.mu.Unlock()
	return "", s, nil
}

func (d *fakeDevice) MAC(context.Context) (string, error) {
	if d.mac == "" {
		return "", errors.New("the TV did not say")
	}
	return d.mac, nil
}

func (d *fakeDevice) firstSession() *fakeSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sessions[0]
}

// fakeSession is a pairing with a code on a fake TV.
type fakeSession struct {
	mu                 sync.Mutex
	code, key          string
	endOnWrong, closed bool
}

func (s *fakeSession) Submit(_ context.Context, pin string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return "", fmt.Errorf("fake: %w", tv.ErrPairingEnded)
	case pin != s.code && s.endOnWrong:
		s.closed = true
		return "", fmt.Errorf("fake: %w", tv.ErrPairingEnded)
	case pin != s.code:
		return "", fmt.Errorf("fake: %w", tv.ErrWrongPIN)
	}
	return s.key, nil
}

func (s *fakeSession) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

func (s *fakeSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (d *fakeDevice) record(c string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, c)
	return d.err
}

func (d *fakeDevice) PowerOn(context.Context) error  { return d.record("on") }
func (d *fakeDevice) PowerOff(context.Context) error { return d.record("off") }
func (d *fakeDevice) SetVolume(_ context.Context, p int) error {
	return d.record(fmt.Sprint("volume ", p))
}
func (d *fakeDevice) SetInput(_ context.Context, in tv.Input) error {
	return d.record("input " + string(in))
}

func (d *fakeDevice) Pair(ctx context.Context) (string, error) {
	if d.beforePair != nil {
		d.beforePair(ctx)
	}
	_ = d.record("pair")
	return d.pairKey, d.pairErr
}

func (d *fakeDevice) IsOn(context.Context) (bool, error) {
	switch d.power {
	case "on":
		return true, nil
	case "standby":
		return false, nil
	}
	return false, tv.ErrUnreachable
}

func (d *fakeDevice) log() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

type fixture struct {
	store   *store.Store
	devices map[string]*fakeDevice // by TV id
	arp     map[string]bool        // hosts that answer ARP
	found   []discovery.Device     // what Discover and Probe see
	session *mcp.ClientSession
	// progress gets the client's progress notifications; beforeDiscover, if set, runs at the start of Discover.
	progress       chan *mcp.ProgressNotificationParams
	beforeDiscover func(context.Context)
	// reply answers the tools' questions, as the hub's admin does; asked records them.
	reply func(*mcp.ElicitParams) *mcp.ElicitResult
	asked []*mcp.ElicitParams
}

// codes makes the fixture enter these codes in turn; "" closes the question instead.
func (f *fixture) codes(codes ...string) {
	f.reply = func(*mcp.ElicitParams) *mcp.ElicitResult {
		c := codes[0]
		codes = codes[1:]
		if c == "" {
			return &mcp.ElicitResult{Action: "cancel"}
		}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"onscreen": c}}
	}
}

func newFixture(t *testing.T, tvs ...store.TV) *fixture {
	t.Helper()
	f := &fixture{
		store: store.New(t.TempDir()), devices: map[string]*fakeDevice{}, arp: map[string]bool{},
		progress: make(chan *mcp.ProgressNotificationParams, 10),
	}
	for _, x := range tvs {
		if err := f.store.Add(x); err != nil {
			t.Fatal(err)
		}
		f.devices[x.ID] = &fakeDevice{pairKey: "new-key", code: "12345678", pinKey: secretKey}
	}
	env := Env{
		Store: f.store,
		Open: func(x store.TV) (Device, error) {
			d, ok := f.devices[x.ID]
			if !ok {
				return nil, errors.New("no fake device")
			}
			return d, nil
		},
		Discover: func(ctx context.Context) ([]discovery.Device, error) {
			if f.beforeDiscover != nil {
				f.beforeDiscover(ctx)
			}
			return f.found, nil
		},
		Probe: func(_ context.Context, host string) (discovery.Device, error) {
			for _, d := range f.found {
				if d.Host == host {
					return d, nil
				}
			}
			return discovery.Device{}, errors.New("no answer")
		},
		HasARP: func(_ context.Context, host string) bool { return f.arp[host] },
	}
	ctx := t.Context()
	srvT, cliT := mcp.NewInMemoryTransports()
	ss, err := New(env, "1.2.3").Connect(ctx, srvT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			f.progress <- req.Params
		},
		ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			f.asked = append(f.asked, req.Params)
			if f.reply == nil {
				return nil, errors.New("no one to ask")
			}
			return f.reply(req.Params), nil
		},
	}).Connect(ctx, cliT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	f.session = cs
	return f
}

var (
	livingRoom = store.TV{
		ID: "tv", Name: "Living room TV", Family: store.FamilyLGWebOS,
		Host: "192.0.2.66", MAC: "02:00:00:00:00:01", Model: "49XX0000-ZZ", Key: secretKey,
	}
	bedroom = store.TV{
		ID: "bedroom", Name: "Bedroom", Family: store.FamilyLGWebOS,
		Host: "192.0.2.67", MAC: "02:00:00:00:00:02", Model: "43XX0100",
	}
)

type reply struct {
	isError bool
	images  []*mcp.ImageContent
	text    string
	data    map[string]any
	raw     string // the whole result as JSON
}

func (f *fixture) call(t *testing.T, name string, args map[string]any) reply {
	t.Helper()
	return f.callWith(t, name, args, nil)
}

// callWith calls a tool with a progress token, as the hub does for the admin, when token is not nil.
func (f *fixture) callWith(t *testing.T, name string, args map[string]any, token any) reply {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	params := &mcp.CallToolParams{Name: name, Arguments: args}
	if token != nil {
		params.SetProgressToken(token)
	}
	res, err := f.session.CallTool(t.Context(), params)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), secretKey) {
		t.Errorf("%s leaked the pairing key: %s", name, raw)
	}
	r := reply{isError: res.IsError, raw: string(raw)}
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			r.text += c.Text
		case *mcp.ImageContent:
			r.images = append(r.images, c)
		}
	}
	if res.StructuredContent != nil {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, &r.data); err != nil {
			t.Fatalf("%s: structured content %s: %v", name, b, err)
		}
	}
	// The hub's REST façade passes on only the structured content, so it must carry the text too.
	if !r.isError && (r.text == "" || r.data["message"] != r.text) {
		t.Errorf("%s: structured message %q, want the text %q", name, r.data["message"], r.text)
	}
	return r
}

func TestToolList(t *testing.T) {
	f := newFixture(t)
	init := f.session.InitializeResult()
	if s := init.ServerInfo; s.Name != "homie-tv" || s.Title != "TV" || s.Version != "1.2.3" {
		t.Errorf("serverInfo = %+v", s)
	}
	if init.Instructions == "" {
		t.Error("no instructions")
	}

	res, err := f.session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	type want struct {
		admin     bool
		inventory bool
		timeout   float64 // 0 = hub default
		readOnly  bool
	}
	wants := map[string]want{
		"tv_list":       {inventory: true, readOnly: true},
		"tv_power_on":   {timeout: 60},
		"tv_power_off":  {},
		"tv_set_volume": {},
		"tv_set_input":  {},
		"tv_screenshot": {timeout: 60, readOnly: true},
		"tv_discover":   {admin: true, timeout: 30, readOnly: true},
		"tv_add":        {admin: true},
		"tv_pair":       {admin: true, timeout: 180},
		"tv_pair_code":  {admin: true, timeout: 180},
		"tv_remove":     {admin: true},
		"tv_rename":     {admin: true},
	}
	var assistant, admin int
	for _, tool := range res.Tools {
		w, ok := wants[tool.Name]
		if !ok {
			t.Errorf("unexpected tool %s", tool.Name)
			continue
		}
		delete(wants, tool.Name)
		if err := pluginkit.CheckToolName("tv", tool.Name); err != nil {
			t.Error(err)
		}
		if tool.Description == "" || tool.Title == "" {
			t.Errorf("%s: no title or description", tool.Name)
		}
		if aud, _ := tool.Meta[pluginkit.MetaAudience].(string); (aud == "admin") != w.admin {
			t.Errorf("%s: audience %q, want admin=%v", tool.Name, aud, w.admin)
		}
		if w.admin {
			admin++
		} else {
			assistant++
		}
		if role, _ := tool.Meta[pluginkit.MetaRole].(string); (role == "inventory") != w.inventory {
			t.Errorf("%s: role %q, want inventory=%v", tool.Name, role, w.inventory)
		}
		if got, _ := tool.Meta[pluginkit.MetaTimeout].(float64); got != w.timeout {
			t.Errorf("%s: timeout %v, want %v", tool.Name, got, w.timeout)
		}
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint != w.readOnly {
			t.Errorf("%s: annotations %+v, want readOnly=%v", tool.Name, tool.Annotations, w.readOnly)
		}
		checkRussian(t, tool)
	}
	if len(wants) != 0 {
		t.Errorf("missing tools: %v", wants)
	}
	if assistant != 6 || admin != 6 {
		t.Errorf("%d assistant and %d admin tools, want 6 and 6", assistant, admin)
	}
}

func TestCommandsOnTheOnlyTV(t *testing.T) {
	tests := []struct {
		tool string
		args map[string]any
		call string
		text string
		data string
	}{
		{"tv_power_on", nil, "on", "Living room TV is on.", `{"message":"Living room TV is on.","state":"on","tv":"tv"}`},
		{"tv_power_off", nil, "off", "Living room TV is off.", `{"message":"Living room TV is off.","state":"off","tv":"tv"}`},
		{"tv_set_volume", map[string]any{"percent": 20}, "volume 20", "Living room TV volume is 20%.",
			`{"message":"Living room TV volume is 20%.","tv":"tv","volume":20}`},
		{"tv_set_volume", map[string]any{"percent": 0}, "volume 0", "Living room TV volume is 0%.",
			`{"message":"Living room TV volume is 0%.","tv":"tv","volume":0}`},
		{"tv_set_input", map[string]any{"input": "hdmi2"}, "input hdmi2", "Living room TV is on HDMI 2.",
			`{"input":"hdmi2","message":"Living room TV is on HDMI 2.","tv":"tv"}`},
		{"tv_set_input", map[string]any{"input": "tv"}, "input tv", "Living room TV is on live TV.",
			`{"input":"tv","message":"Living room TV is on live TV.","tv":"tv"}`},
	}
	for _, tt := range tests {
		t.Run(tt.tool+" "+tt.call, func(t *testing.T) {
			f := newFixture(t, livingRoom)
			r := f.call(t, tt.tool, tt.args)
			if r.isError || r.text != tt.text {
				t.Errorf("result = %v %q, want %q", r.isError, r.text, tt.text)
			}
			if got, _ := json.Marshal(r.data); string(got) != tt.data {
				t.Errorf("structured = %s, want %s", got, tt.data)
			}
			if got := f.devices["tv"].log(); !slices.Equal(got, []string{tt.call}) {
				t.Errorf("device calls = %v, want [%s]", got, tt.call)
			}
		})
	}
}

func TestBadArguments(t *testing.T) {
	tests := []struct {
		tool string
		args map[string]any
	}{
		{"tv_set_volume", map[string]any{"percent": 101}},
		{"tv_set_volume", map[string]any{"percent": -1}},
		{"tv_set_volume", map[string]any{}},
		{"tv_set_input", map[string]any{"input": "usb"}},
		{"tv_set_input", map[string]any{"input": "hdmi5"}},
	}
	for _, tt := range tests {
		f := newFixture(t, livingRoom)
		if r := f.call(t, tt.tool, tt.args); !r.isError {
			t.Errorf("%s %v: no error, got %q", tt.tool, tt.args, r.text)
		}
		if calls := f.devices["tv"].log(); len(calls) != 0 {
			t.Errorf("%s %v reached the TV: %v", tt.tool, tt.args, calls)
		}
	}
}

func TestPickingATV(t *testing.T) {
	f := newFixture(t, livingRoom, bedroom)
	tests := []struct {
		tv      string
		device  string // the device that must get the call; "" for an error
		inError []string
	}{
		{"", "", []string{"Which TV?", `"tv" (Living room TV)`, `"bedroom" (Bedroom)`}},
		{"bedroom", "bedroom", nil},
		{"living ROOM tv", "tv", nil},
		{"kitchen", "", []string{`no TV "kitchen"`, `"bedroom"`}},
	}
	for _, tt := range tests {
		r := f.call(t, "tv_power_off", map[string]any{"tv": tt.tv})
		if (tt.device == "") != r.isError {
			t.Errorf("tv=%q: isError=%v %q", tt.tv, r.isError, r.text)
		}
		for _, s := range tt.inError {
			if !strings.Contains(r.text, s) {
				t.Errorf("tv=%q: %q does not mention %q", tt.tv, r.text, s)
			}
		}
		if tt.device != "" {
			if calls := f.devices[tt.device].log(); len(calls) == 0 {
				t.Errorf("tv=%q: %s got no call", tt.tv, tt.device)
			}
		}
	}
}

func TestNoTVs(t *testing.T) {
	f := newFixture(t)
	if r := f.call(t, "tv_power_on", nil); !r.isError || !strings.Contains(r.text, "No TV is set up") {
		t.Errorf("power_on = %v %q", r.isError, r.text)
	}
	r := f.call(t, "tv_list", nil)
	if r.isError || !strings.Contains(r.raw, `"items":[]`) {
		t.Errorf("list = %v %s", r.isError, r.raw)
	}
}

func TestErrorHints(t *testing.T) {
	tests := []struct {
		tool string
		args map[string]any
		err  error
		hint string
	}{
		{"tv_power_off", nil, fmt.Errorf("x: %w", tv.ErrNotPaired), "not paired"},
		{"tv_set_volume", map[string]any{"percent": 5}, fmt.Errorf("x: %w", tv.ErrUnreachable), "Turn it on first"},
		{"tv_power_on", nil, fmt.Errorf("x: %w", tv.ErrUnreachable), "Mobile TV On"},
		{"tv_set_input", map[string]any{"input": "hdmi1"}, errors.New("401 insufficient permissions"), "insufficient permissions"},
	}
	for _, tt := range tests {
		f := newFixture(t, livingRoom)
		f.devices["tv"].err = tt.err
		r := f.call(t, tt.tool, tt.args)
		if !r.isError || !strings.Contains(r.text, tt.hint) {
			t.Errorf("%s with %v = %v %q, want a hint %q", tt.tool, tt.err, r.isError, r.text, tt.hint)
		}
	}
}

func TestScreenshot(t *testing.T) {
	f := newFixture(t, livingRoom)
	pic := []byte("\xff\xd8not really a jpeg, the fake TV does not care")
	f.devices["tv"].shot = tv.Screenshot{
		Data: pic, MIME: "image/jpeg", Width: 960, Height: 540, Method: "DISPLAY", Tried: []string{"DISPLAY"},
	}
	r := f.call(t, "tv_screenshot", nil)
	if r.isError || r.text != "Screenshot of Living room TV: 960x540, 1 KB." {
		t.Errorf("result = %v %q", r.isError, r.text)
	}
	if len(r.images) != 1 || r.images[0].MIMEType != "image/jpeg" || !bytes.Equal(r.images[0].Data, pic) {
		t.Errorf("images = %+v, want the one the TV gave", r.images)
	}
	want := `{"black":false,"bytes":` + fmt.Sprint(len(pic)) + `,"height":540,"message":"Screenshot of Living room TV: 960x540, 1 KB.",` +
		`"method":"DISPLAY","mime":"image/jpeg","tried":["DISPLAY"],"tv":"tv","width":960}`
	if got, _ := json.Marshal(r.data); string(got) != want {
		t.Errorf("structured = %s, want %s", got, want)
	}
	if got := f.devices["tv"].log(); !slices.Equal(got, []string{"screenshot"}) {
		t.Errorf("device calls = %v", got)
	}
}

func TestScreenshotBlack(t *testing.T) {
	f := newFixture(t, livingRoom)
	f.devices["tv"].shot = tv.Screenshot{
		Data: []byte("black"), MIME: "image/png", Width: 960, Height: 540, Method: "DISPLAY", Black: true,
		Tried: []string{"DISPLAY", "VIDEO"},
	}
	r := f.call(t, "tv_screenshot", nil)
	if r.isError || len(r.images) != 1 || r.images[0].MIMEType != "image/png" {
		t.Fatalf("a black screenshot is still a result: %v %q %v", r.isError, r.text, r.images)
	}
	for _, want := range []string{"black", "DISPLAY, VIDEO", "HDCP", "no signal"} {
		if !strings.Contains(r.text, want) {
			t.Errorf("text %q does not say %q", r.text, want)
		}
	}
	if r.data["black"] != true {
		t.Errorf("structured black = %v", r.data["black"])
	}
}

func TestScreenshotErrors(t *testing.T) {
	tests := []struct {
		err   error
		hints []string
	}{
		{fmt.Errorf("x: %w", tv.ErrNotPaired), []string{"not paired", "Pair it in the Homie admin"}},
		{fmt.Errorf("x: %w", tv.ErrUnreachable), []string{"Turn it on first"}},
		{fmt.Errorf("x: %w", tv.ErrScreenshotNotPermitted), []string{"Re-pair the TV in the Homie admin to allow screenshots", "webOS 6"}},
		{fmt.Errorf("x: %w", tv.ErrScreenshotUnsupported), []string{"no screenshot call"}},
		{fmt.Errorf("x: %w (CAPTURE_ERROR_01)", tv.ErrScreenshotRefused), []string{"refused", "CAPTURE_ERROR_01", "HDMI"}},
		{errors.New("the TV sent a broken picture"), []string{"did not do it", "broken picture"}},
	}
	for _, tt := range tests {
		f := newFixture(t, livingRoom)
		f.devices["tv"].err = tt.err
		r := f.call(t, "tv_screenshot", nil)
		if !r.isError || len(r.images) != 0 {
			t.Errorf("%v: result %v %q with %d images, want an error", tt.err, r.isError, r.text, len(r.images))
		}
		for _, hint := range tt.hints {
			if !strings.Contains(r.text, hint) {
				t.Errorf("%v: %q does not say %q", tt.err, r.text, hint)
			}
		}
	}
}

func TestScreenshotPicksTheTV(t *testing.T) {
	f := newFixture(t, livingRoom, bedroom)
	f.devices["bedroom"].shot = tv.Screenshot{Data: []byte("x"), MIME: "image/jpeg", Width: 1, Height: 1}
	if r := f.call(t, "tv_screenshot", nil); !r.isError || !strings.Contains(r.text, "Which TV?") {
		t.Errorf("without a name: %v %q", r.isError, r.text)
	}
	if r := f.call(t, "tv_screenshot", map[string]any{"tv": "bedroom"}); r.isError || !strings.HasPrefix(r.text, "Screenshot of Bedroom") {
		t.Errorf("bedroom: %v %q", r.isError, r.text)
	}
	if got := f.devices["tv"].log(); len(got) != 0 {
		t.Errorf("the living room got %v", got)
	}
}

func TestListStates(t *testing.T) {
	kitchen := store.TV{ID: "kitchen", Name: "Kitchen", Family: store.FamilyLGWebOS, Host: "192.0.2.68", Key: "k2"}
	hall := store.TV{ID: "hall", Name: "Hall", Family: store.FamilyLGWebOS, Host: "192.0.2.69", Key: "k3"}
	f := newFixture(t, livingRoom, bedroom, kitchen, hall)
	f.devices["tv"].power = "on"
	f.arp[bedroom.Host] = true // no answer, but its network card answers ARP
	f.devices["hall"].power = "standby"
	r := f.call(t, "tv_list", nil)
	if r.isError {
		t.Fatal(r.text)
	}
	var got struct{ Items []Item }
	b, _ := json.Marshal(r.data)
	_ = json.Unmarshal(b, &got)
	want := []Item{
		{ID: "tv", Name: "Living room TV", Subtitle: "49XX0000-ZZ · 192.0.2.66", State: "on"},
		{ID: "bedroom", Name: "Bedroom", Subtitle: "43XX0100 · 192.0.2.67 · not paired", State: "off"},
		{ID: "kitchen", Name: "Kitchen", Subtitle: "192.0.2.68", State: "offline"},
		{ID: "hall", Name: "Hall", Subtitle: "192.0.2.69", State: "off"},
	}
	if !slices.Equal(got.Items, want) {
		t.Errorf("items = %+v\nwant %+v", got.Items, want)
	}
	for _, line := range []string{"Living room TV (tv) is on.", "Hall (hall) is off."} {
		if !strings.Contains(r.text, line) {
			t.Errorf("text = %q, want %q in it", r.text, line)
		}
	}
}

func TestDiscover(t *testing.T) {
	f := newFixture(t, livingRoom)
	f.found = []discovery.Device{
		{Host: "192.0.2.66", Name: "[LG] webOS TV XX0000", Model: "49XX0000-ZZ", MAC: "02:00:00:00:00:01"},
		{Host: "192.0.2.70", Name: "[LG] webOS TV OLED", Model: "OLED55C1", MAC: "aa:bb:cc:dd:ee:ff"},
	}
	r := f.call(t, "tv_discover", nil)
	if r.isError {
		t.Fatal(r.text)
	}
	want := `{"message":"Found 2 TV(s): [LG] webOS TV XX0000 at 192.0.2.66 (49XX0000-ZZ), already added as tv; ` +
		`[LG] webOS TV OLED at 192.0.2.70 (OLED55C1).",` +
		`"tvs":[{"added":"tv","host":"192.0.2.66","mac":"02:00:00:00:00:01","model":"49XX0000-ZZ","name":"[LG] webOS TV XX0000"},` +
		`{"host":"192.0.2.70","mac":"aa:bb:cc:dd:ee:ff","model":"OLED55C1","name":"[LG] webOS TV OLED"}]}`
	if got, _ := json.Marshal(r.data); string(got) != want {
		t.Errorf("structured = %s\nwant %s", got, want)
	}
	if !strings.Contains(r.text, "already added as tv") {
		t.Errorf("text = %q", r.text)
	}

	f.found = nil
	if r := f.call(t, "tv_discover", nil); r.isError || !strings.Contains(r.text, "No LG webOS TV answered") {
		t.Errorf("empty discover = %v %q", r.isError, r.text)
	}
}

func TestAdd(t *testing.T) {
	f := newFixture(t)
	f.found = []discovery.Device{
		{Host: "192.0.2.66", Name: "[LG] webOS TV XX0000", Model: "49XX0000-ZZ", MAC: "02:00:00:00:00:01"},
		{Host: "192.0.2.67", Name: "[LG] webOS TV XX0100", Model: "43XX0100", MAC: "02:00:00:00:00:02"},
		{Host: "192.0.2.68", Name: "[LG] webOS TV", Model: "X"},
	}
	r := f.call(t, "tv_add", map[string]any{"host": "192.0.2.66"})
	if r.isError {
		t.Fatal(r.text)
	}
	got, err := f.store.Get("tv")
	want := store.TV{ID: "tv", Name: "webOS TV XX0000", Family: store.FamilyLGWebOS, Host: "192.0.2.66",
		MAC: "02:00:00:00:00:01", Model: "49XX0000-ZZ"}
	if err != nil || got != want {
		t.Errorf("stored %+v, %v\nwant %+v", got, err, want)
	}

	errs := []struct {
		args map[string]any
		text string
	}{
		{map[string]any{"host": "192.0.2.66"}, "already added"},
		{map[string]any{"host": "192.0.2.99"}, "No LG webOS TV answered"},
		{map[string]any{"host": "192.0.2.67", "name": "WEBOS tv xx0000"}, "already called"},
		{map[string]any{"host": "192.0.2.67", "id": "tv"}, "taken"},
		{map[string]any{"host": "192.0.2.67", "id": "Bad Id"}, ""},
	}
	for _, e := range errs {
		if r := f.call(t, "tv_add", e.args); !r.isError || !strings.Contains(r.text, e.text) {
			t.Errorf("add %v = %v %q, want an error with %q", e.args, r.isError, r.text, e.text)
		}
	}

	r = f.call(t, "tv_add", map[string]any{"host": "192.0.2.67", "name": "Bedroom"})
	if r.isError {
		t.Fatal(r.text)
	}
	if _, err := f.store.Get("tv-2"); err != nil {
		t.Errorf("second TV id: %v", err)
	}
	if !strings.Contains(r.raw, `"paired":false`) || !strings.Contains(r.text, "tv_pair_code") {
		t.Errorf("result %s", r.raw)
	}

	// No MAC address in the ARP table: added all the same, the address comes with the pairing.
	r = f.call(t, "tv_add", map[string]any{"host": "192.0.2.68"})
	if r.isError || !strings.Contains(r.text, "read when it pairs") {
		t.Fatalf("add without a MAC = %v %q", r.isError, r.text)
	}
	if got, err := f.store.Get("tv-3"); err != nil || got.MAC != "" || got.Host != "192.0.2.68" {
		t.Errorf("stored %+v, %v", got, err)
	}
}

func TestPair(t *testing.T) {
	unpaired := bedroom
	f := newFixture(t, unpaired)
	f.devices["bedroom"].pairKey = secretKey
	r := f.call(t, "tv_pair", map[string]any{"tv": "bedroom"})
	if r.isError || r.text != "Paired with Bedroom." || !strings.Contains(r.raw, `"paired":true`) {
		t.Fatalf("pair = %v %s", r.isError, r.raw)
	}
	if got, _ := f.store.Get("bedroom"); got.Key != secretKey || got.MAC != bedroom.MAC {
		t.Errorf("stored key %q, MAC %q: a TV that does not say keeps the MAC from tv_add", got.Key, got.MAC)
	}

	// The MAC address the TV reports replaces the one from the ARP table.
	f = newFixture(t, unpaired)
	f.devices["bedroom"].pairKey = secretKey
	f.devices["bedroom"].mac = "02:00:00:00:00:aa"
	if r := f.call(t, "tv_pair", map[string]any{"tv": "bedroom"}); r.isError || r.text != "Paired with Bedroom." {
		t.Fatalf("pair = %v %q", r.isError, r.text)
	}
	if got, _ := f.store.Get("bedroom"); got.MAC != "02:00:00:00:00:aa" {
		t.Errorf("stored MAC %q, want the TV's own", got.MAC)
	}

	// Both of the TV's addresses: the one from tv_add tells which interface it is on; without it, both are kept.
	f = newFixture(t, unpaired)
	f.devices["bedroom"].mac = "02:00:00:00:00:0a," + bedroom.MAC
	f.call(t, "tv_pair", map[string]any{"tv": "bedroom"})
	if got, _ := f.store.Get("bedroom"); got.MAC != bedroom.MAC {
		t.Errorf("stored MAC %q, want the one from tv_add", got.MAC)
	}
	noMAC := bedroom
	noMAC.MAC = ""
	f = newFixture(t, noMAC)
	f.devices["bedroom"].mac = "02:00:00:00:00:0a,02:00:00:00:00:0b"
	f.call(t, "tv_pair", map[string]any{"tv": "bedroom"})
	if got, _ := f.store.Get("bedroom"); got.MAC != "02:00:00:00:00:0a,02:00:00:00:00:0b" {
		t.Errorf("stored MAC %q, want both", got.MAC)
	}

	// No MAC address at all: paired, with a warning.
	f = newFixture(t, noMAC)
	if r := f.call(t, "tv_pair", map[string]any{"tv": "bedroom"}); r.isError || !strings.Contains(r.text, "did not say its MAC") {
		t.Errorf("pair without a MAC = %v %q", r.isError, r.text)
	}

	tests := []struct {
		err  error
		hint string
	}{
		{fmt.Errorf("x: %w", tv.ErrUnreachable), "Turn it on"},
		{errors.New("lgwebos: registration refused: 403 User rejected pairing"), "press OK on the TV remote"},
	}
	for _, tt := range tests {
		f := newFixture(t, unpaired)
		f.devices["bedroom"].pairErr = tt.err
		r := f.call(t, "tv_pair", map[string]any{"tv": "bedroom"})
		if !r.isError || !strings.Contains(r.text, tt.hint) {
			t.Errorf("pair with %v = %v %q", tt.err, r.isError, r.text)
		}
		if got, _ := f.store.Get("bedroom"); got.Key != "" {
			t.Error("a failed pairing stored a key")
		}
	}
}

// TestPairWithCode pairs in one call: the TV shows its code, the question asks for it, a wrong code is asked for
// again, and the right one pairs and saves the TV's own MAC address.
func TestPairWithCode(t *testing.T) {
	f := newFixture(t, bedroom)
	d := f.devices["bedroom"]
	d.mac = "02:00:00:00:00:aa"
	f.codes("0000 0000", " 1234 5678 ") // a wrong code, then the right one with spaces, as people type them
	r := f.call(t, "tv_pair_code", map[string]any{"tv": "bedroom"})
	if r.isError || r.text != "Paired with Bedroom." || !strings.Contains(r.raw, `"paired":true`) {
		t.Fatalf("pair code = %v %s", r.isError, r.raw)
	}
	if got, _ := f.store.Get("bedroom"); got.Key != secretKey || got.MAC != "02:00:00:00:00:aa" {
		t.Errorf("stored key %q, MAC %q", got.Key, got.MAC)
	}
	if len(f.asked) != 2 {
		t.Fatalf("asked %d times, want 2", len(f.asked))
	}
	first, again := f.asked[0], f.asked[1]
	if first.Message != "Enter the code Bedroom shows on its screen." ||
		again.Message != "Bedroom did not accept the code 00000000. Check the code on the TV screen and enter it again." {
		t.Errorf("questions %q, %q", first.Message, again.Message)
	}
	i18n, _ := json.Marshal(first.Meta[pluginkit.MetaI18n])
	if want := `{"ru":{"message":"Введите код с экрана телевизора «Bedroom».","properties":{"onscreen":"Код с экрана"}}}`; string(i18n) != want {
		t.Errorf("question texts %s, want %s", i18n, want)
	}
	schema, _ := json.Marshal(first.RequestedSchema)
	if !strings.Contains(string(schema), `"required":["onscreen"]`) || !strings.Contains(string(schema), `"minLength":1`) {
		t.Errorf("question form %s", schema)
	}
	if len(d.sessions) != 1 || !d.firstSession().isClosed() {
		t.Errorf("%d pairings, the finished one closed: %v", len(d.sessions), len(d.sessions) > 0 && d.firstSession().isClosed())
	}
}

func TestPairWithCodeFailures(t *testing.T) {
	t.Run("the question closed", func(t *testing.T) {
		f := newFixture(t, bedroom)
		f.codes("")
		r := f.call(t, "tv_pair_code", map[string]any{"tv": "bedroom"})
		if !r.isError || r.text != "Pairing Bedroom with a code was cancelled; it is not paired." {
			t.Errorf("closed = %v %q", r.isError, r.text)
		}
		if !f.devices["bedroom"].firstSession().isClosed() {
			t.Error("the pairing stayed open")
		}
	})
	t.Run("the TV ends the pairing", func(t *testing.T) {
		f := newFixture(t, bedroom)
		f.devices["bedroom"].endOnWrong = true
		f.codes("1")
		r := f.call(t, "tv_pair_code", map[string]any{"tv": "bedroom"})
		if !r.isError || !strings.Contains(r.text, "was not paired") || !strings.Contains(r.text, "Pair it again") {
			t.Errorf("ended pairing = %v %q", r.isError, r.text)
		}
	})
	t.Run("no code shown", func(t *testing.T) {
		for _, tt := range []struct {
			err  error
			hint string
		}{
			{fmt.Errorf("x: %w", tv.ErrUnreachable), "Turn it on"},
			{errors.New("lgwebos: the TV shows its OK prompt instead of a code"), "OK button on the remote"},
		} {
			f := newFixture(t, bedroom)
			f.devices["bedroom"].startErr = tt.err
			if r := f.call(t, "tv_pair_code", map[string]any{"tv": "bedroom"}); !r.isError || !strings.Contains(r.text, tt.hint) {
				t.Errorf("pair code with %v = %v %q", tt.err, r.isError, r.text)
			}
			if len(f.asked) != 0 {
				t.Error("asked for a code the TV did not show")
			}
		}
	})
	t.Run("the TV still knows Homie", func(t *testing.T) {
		f := newFixture(t, bedroom)
		f.devices["bedroom"].knownKey = secretKey
		if r := f.call(t, "tv_pair_code", map[string]any{"tv": "bedroom"}); r.isError || r.text != "Paired with Bedroom." {
			t.Errorf("pair code with a known key = %v %q", r.isError, r.text)
		}
		if got, _ := f.store.Get("bedroom"); got.Key != secretKey || len(f.asked) != 0 {
			t.Errorf("stored key %q, asked %d times", got.Key, len(f.asked))
		}
	})
	t.Run("the code expires", func(t *testing.T) {
		old := pinTTL
		pinTTL = 10 * time.Millisecond
		t.Cleanup(func() { pinTTL = old })
		f := newFixture(t, bedroom)
		d := f.devices["bedroom"]
		f.reply = func(*mcp.ElicitParams) *mcp.ElicitResult { // the person takes longer than the TV waits
			deadline := time.Now().Add(5 * time.Second)
			for !d.firstSession().isClosed() && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"onscreen": "12345678"}}
		}
		r := f.call(t, "tv_pair_code", map[string]any{"tv": "bedroom"})
		if !r.isError || !strings.Contains(r.text, "has ended") {
			t.Errorf("a code after expiry = %v %q", r.isError, r.text)
		}
		if got, _ := f.store.Get("bedroom"); got.Key != "" {
			t.Error("an expired pairing stored a key")
		}
	})
}

func TestRemoveAndRename(t *testing.T) {
	f := newFixture(t, livingRoom, bedroom)
	if r := f.call(t, "tv_rename", map[string]any{"tv": "bedroom", "name": "living room tv"}); !r.isError {
		t.Errorf("rename to a taken name = %q", r.text)
	}
	r := f.call(t, "tv_rename", map[string]any{"tv": "bedroom", "name": " Kids room "})
	if r.isError || r.text != "Renamed Bedroom to Kids room." {
		t.Errorf("rename = %v %q", r.isError, r.text)
	}
	if got, _ := f.store.Get("bedroom"); got.Name != "Kids room" {
		t.Errorf("stored name %q", got.Name)
	}
	r = f.call(t, "tv_remove", map[string]any{"tv": "Kids room"})
	if r.isError || r.text != "Removed Kids room." {
		t.Errorf("remove = %v %q", r.isError, r.text)
	}
	if _, err := f.store.Get("bedroom"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Get after remove = %v", err)
	}
	if r := f.call(t, "tv_remove", map[string]any{"tv": "bedroom"}); !r.isError {
		t.Error("removing twice gave no error")
	}
}

// checkRussian checks that a listed tool has a Russian title, description and a label for every input property, and
// that every tv argument is marked as a TV from the inventory.
func checkRussian(t *testing.T, tool *mcp.Tool) {
	t.Helper()
	i18n, _ := tool.Meta[pluginkit.MetaI18n].(map[string]any)
	ru, _ := i18n["ru"].(map[string]any)
	title, _ := ru["title"].(string)
	desc, _ := ru["description"].(string)
	if title == "" || desc == "" || !cyrillic(title) || !cyrillic(desc) {
		t.Errorf("%s: Russian texts %v", tool.Name, ru)
	}
	labels, _ := ru["properties"].(map[string]any)
	schema, _ := tool.InputSchema.(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	for name, p := range props {
		if label, _ := labels[name].(string); !cyrillic(label) {
			t.Errorf("%s: no Russian label for %q (labels %v)", tool.Name, name, labels)
		}
		ref, _ := p.(map[string]any)[pluginkit.SchemaRef].(string)
		if (name == "tv") != (ref == pluginkit.RefInventory) {
			t.Errorf("%s: property %q has %s %q", tool.Name, name, pluginkit.SchemaRef, ref)
		}
	}
	for name := range labels {
		if _, ok := props[name]; !ok {
			t.Errorf("%s: label for unknown property %q", tool.Name, name)
		}
	}
}

func cyrillic(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r >= 'А' && r <= 'я' })
}

// TestProgress checks the progress reports of tv_pair and tv_discover. The fakes wait for the report before they
// finish, so it surely arrives while the call runs.
func TestProgress(t *testing.T) {
	waitReport := func(f *fixture, got **mcp.ProgressNotificationParams) func(context.Context) {
		return func(ctx context.Context) {
			select {
			case *got = <-f.progress:
			case <-ctx.Done():
			}
		}
	}
	check := func(t *testing.T, p *mcp.ProgressNotificationParams, token, message, ru string) {
		t.Helper()
		if p == nil {
			t.Fatal("no progress report")
		}
		i18n, _ := p.Meta[pluginkit.MetaI18n].(map[string]any)
		if p.ProgressToken != token || p.Progress != 1 || p.Message != message || i18n["ru"] != ru {
			t.Errorf("report = %+v", p)
		}
	}

	t.Run("pair", func(t *testing.T) {
		f := newFixture(t, bedroom)
		var got *mcp.ProgressNotificationParams
		f.devices["bedroom"].beforePair = waitReport(f, &got)
		if r := f.callWith(t, "tv_pair", map[string]any{"tv": "bedroom"}, "p-1"); r.isError {
			t.Fatal(r.text)
		}
		check(t, got, "p-1", "Press OK on the TV remote", "Нажмите OK на пульте телевизора")
	})
	t.Run("discover", func(t *testing.T) {
		f := newFixture(t)
		var got *mcp.ProgressNotificationParams
		f.beforeDiscover = waitReport(f, &got)
		if r := f.callWith(t, "tv_discover", nil, "d-1"); r.isError {
			t.Fatal(r.text)
		}
		check(t, got, "d-1", "Looking for TVs on the home network", "Ищу телевизоры в домашней сети")
	})
}
