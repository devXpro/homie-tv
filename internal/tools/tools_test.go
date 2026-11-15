package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/devXpro/gpt-home/pluginkit"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/devXpro/gpt-tv/internal/discovery"
	"github.com/devXpro/gpt-tv/internal/store"
	"github.com/devXpro/gpt-tv/tv"
)

const secretKey = "very-secret-client-key"

// fakeDevice records the commands it gets.
type fakeDevice struct {
	mu      sync.Mutex
	calls   []string
	on      bool
	err     error  // returned by every command
	pairKey string // what Pair returns
	pairErr error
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

func (d *fakeDevice) Pair(context.Context) (string, error) {
	_ = d.record("pair")
	return d.pairKey, d.pairErr
}

func (d *fakeDevice) Hello(context.Context) error {
	if d.on {
		return nil
	}
	return tv.ErrUnreachable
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
}

func newFixture(t *testing.T, tvs ...store.TV) *fixture {
	t.Helper()
	f := &fixture{store: store.New(t.TempDir()), devices: map[string]*fakeDevice{}, arp: map[string]bool{}}
	for _, x := range tvs {
		if err := f.store.Add(x); err != nil {
			t.Fatal(err)
		}
		f.devices[x.ID] = &fakeDevice{pairKey: "new-key"}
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
		Discover: func(context.Context) ([]discovery.Device, error) { return f.found, nil },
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
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, cliT, nil)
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
		Host: "192.168.68.66", MAC: "20:3d:bd:38:e1:c8", Model: "49UJ634V-ZD", Key: secretKey,
	}
	bedroom = store.TV{
		ID: "bedroom", Name: "Bedroom", Family: store.FamilyLGWebOS,
		Host: "192.168.68.67", MAC: "20:3d:bd:38:e1:c9", Model: "43UK6300",
	}
)

type reply struct {
	isError bool
	text    string
	data    map[string]any
	raw     string // the whole result as JSON
}

func (f *fixture) call(t *testing.T, name string, args map[string]any) reply {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := f.session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), secretKey) {
		t.Errorf("%s leaked the pairing key: %s", name, raw)
	}
	r := reply{isError: res.IsError, raw: string(raw)}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			r.text += tc.Text
		}
	}
	if res.StructuredContent != nil {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, &r.data); err != nil {
			t.Fatalf("%s: structured content %s: %v", name, b, err)
		}
	}
	return r
}

func TestToolList(t *testing.T) {
	f := newFixture(t)
	init := f.session.InitializeResult()
	if s := init.ServerInfo; s.Name != "gpt-tv" || s.Title != "TV" || s.Version != "1.2.3" {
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
		"tv_discover":   {admin: true, timeout: 15, readOnly: true},
		"tv_add":        {admin: true},
		"tv_pair":       {admin: true, timeout: 180},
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
	}
	if len(wants) != 0 {
		t.Errorf("missing tools: %v", wants)
	}
	if assistant != 5 || admin != 5 {
		t.Errorf("%d assistant and %d admin tools, want 5 and 5", assistant, admin)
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
		{"tv_power_on", nil, "on", "Living room TV is on.", `{"state":"on","tv":"tv"}`},
		{"tv_power_off", nil, "off", "Living room TV is off.", `{"state":"off","tv":"tv"}`},
		{"tv_set_volume", map[string]any{"percent": 20}, "volume 20", "Living room TV volume is 20%.", `{"tv":"tv","volume":20}`},
		{"tv_set_volume", map[string]any{"percent": 0}, "volume 0", "Living room TV volume is 0%.", `{"tv":"tv","volume":0}`},
		{"tv_set_input", map[string]any{"input": "hdmi2"}, "input hdmi2", "Living room TV is on HDMI 2.", `{"input":"hdmi2","tv":"tv"}`},
		{"tv_set_input", map[string]any{"input": "tv"}, "input tv", "Living room TV is on live TV.", `{"input":"tv","tv":"tv"}`},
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

func TestListStates(t *testing.T) {
	kitchen := store.TV{ID: "kitchen", Name: "Kitchen", Family: store.FamilyLGWebOS, Host: "192.168.68.68", Key: "k2"}
	f := newFixture(t, livingRoom, bedroom, kitchen)
	f.devices["tv"].on = true
	f.arp[bedroom.Host] = true
	r := f.call(t, "tv_list", nil)
	if r.isError {
		t.Fatal(r.text)
	}
	var got struct{ Items []Item }
	b, _ := json.Marshal(r.data)
	_ = json.Unmarshal(b, &got)
	want := []Item{
		{ID: "tv", Name: "Living room TV", Subtitle: "49UJ634V-ZD · 192.168.68.66", State: "on"},
		{ID: "bedroom", Name: "Bedroom", Subtitle: "43UK6300 · 192.168.68.67 · not paired", State: "off"},
		{ID: "kitchen", Name: "Kitchen", Subtitle: "192.168.68.68", State: "offline"},
	}
	if !slices.Equal(got.Items, want) {
		t.Errorf("items = %+v\nwant %+v", got.Items, want)
	}
	if !strings.Contains(r.text, "Living room TV (tv) is on.") {
		t.Errorf("text = %q", r.text)
	}
}

func TestDiscover(t *testing.T) {
	f := newFixture(t, livingRoom)
	f.found = []discovery.Device{
		{Host: "192.168.68.66", Name: "[LG] webOS TV UJ634V", Model: "49UJ634V-ZD", MAC: "20:3d:bd:38:e1:c8"},
		{Host: "192.168.68.70", Name: "[LG] webOS TV OLED", Model: "OLED55C1", MAC: "aa:bb:cc:dd:ee:ff"},
	}
	r := f.call(t, "tv_discover", nil)
	if r.isError {
		t.Fatal(r.text)
	}
	want := `{"tvs":[{"added":"tv","host":"192.168.68.66","mac":"20:3d:bd:38:e1:c8","model":"49UJ634V-ZD","name":"[LG] webOS TV UJ634V"},` +
		`{"host":"192.168.68.70","mac":"aa:bb:cc:dd:ee:ff","model":"OLED55C1","name":"[LG] webOS TV OLED"}]}`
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
		{Host: "192.168.68.66", Name: "[LG] webOS TV UJ634V", Model: "49UJ634V-ZD", MAC: "20:3d:bd:38:e1:c8"},
		{Host: "192.168.68.67", Name: "[LG] webOS TV UK6300", Model: "43UK6300", MAC: "20:3d:bd:38:e1:c9"},
		{Host: "192.168.68.68", Name: "[LG] webOS TV", Model: "X"},
	}
	r := f.call(t, "tv_add", map[string]any{"host": "192.168.68.66"})
	if r.isError {
		t.Fatal(r.text)
	}
	got, err := f.store.Get("tv")
	want := store.TV{ID: "tv", Name: "webOS TV UJ634V", Family: store.FamilyLGWebOS, Host: "192.168.68.66",
		MAC: "20:3d:bd:38:e1:c8", Model: "49UJ634V-ZD"}
	if err != nil || got != want {
		t.Errorf("stored %+v, %v\nwant %+v", got, err, want)
	}

	errs := []struct {
		args map[string]any
		text string
	}{
		{map[string]any{"host": "192.168.68.66"}, "already added"},
		{map[string]any{"host": "192.168.68.99"}, "No LG webOS TV answered"},
		{map[string]any{"host": "192.168.68.68"}, "MAC address"},
		{map[string]any{"host": "192.168.68.67", "name": "WEBOS tv uj634v"}, "already called"},
		{map[string]any{"host": "192.168.68.67", "id": "tv"}, "taken"},
		{map[string]any{"host": "192.168.68.67", "id": "Bad Id"}, ""},
	}
	for _, e := range errs {
		if r := f.call(t, "tv_add", e.args); !r.isError || !strings.Contains(r.text, e.text) {
			t.Errorf("add %v = %v %q, want an error with %q", e.args, r.isError, r.text, e.text)
		}
	}

	r = f.call(t, "tv_add", map[string]any{"host": "192.168.68.67", "name": "Bedroom"})
	if r.isError {
		t.Fatal(r.text)
	}
	if _, err := f.store.Get("tv-2"); err != nil {
		t.Errorf("second TV id: %v", err)
	}
	if !strings.Contains(r.raw, `"paired":false`) {
		t.Errorf("result %s", r.raw)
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
	if got, _ := f.store.Get("bedroom"); got.Key != secretKey {
		t.Errorf("stored key %q", got.Key)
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
