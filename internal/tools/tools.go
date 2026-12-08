// Package tools is the MCP face of homie-tv: the tv_* tools the hub exposes to assistants
// and to the admin.
package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/devXpro/homie/pluginkit"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/devXpro/homie-tv/internal/discovery"
	"github.com/devXpro/homie-tv/internal/store"
	"github.com/devXpro/homie-tv/provider/lgwebos"
	"github.com/devXpro/homie-tv/tv"
)

const instructions = "Controls the TVs at home: power, volume (0-100 %) and input (live TV or HDMI 1-4), and can " +
	"take a screenshot of what a TV shows. Leave out `tv` when only one TV is set up. Turning a TV on can take up " +
	"to 40 seconds. A screenshot can come out black when the picture is copy-protected (HDCP), for example from a " +
	"game console or a streaming app on an HDMI input."

// stateProbe bounds the power check that tv_list makes on each TV: a hello, and for a paired TV a registration and
// the power-state request.
const stateProbe = 3 * time.Second

// pinTTL is how long a pairing with a code (tv_pair_code) waits for its code; tests shorten it.
var pinTTL = 2 * time.Minute

// codeKey names tv_pair_code's question; codeField is the code's field in it, a name the admin does not take for a
// secret (it masks "code", "pin" and the like): the code is on the TV screen for anyone to see, and is easier to type
// when the field shows it.
const (
	codeKey   = "code"
	codeField = "onscreen"
)

// Device is what the tools need from one TV.
type Device interface {
	tv.TV
	tv.Pairer
	tv.PINPairer
	tv.MACReader
	tv.Screenshotter
	// IsOn reports whether the TV is on; false with no error means it answers but is in standby. An error means it
	// did not answer. It changes nothing on the TV.
	IsOn(ctx context.Context) (bool, error)
}

// Env is everything the tools touch. Default fills the real implementations.
type Env struct {
	Store    *store.Store
	Open     func(store.TV) (Device, error)
	Discover func(ctx context.Context) ([]discovery.Device, error)
	Probe    func(ctx context.Context, host string) (discovery.Device, error)
	// HasARP tells a TV in standby (its network card still answers ARP) from one that is
	// gone from the network.
	HasARP func(ctx context.Context, host string) bool
}

// Default returns the real environment around st.
func Default(st *store.Store) Env {
	return Env{
		Store:    st,
		Open:     openTV,
		Discover: discovery.Discover,
		Probe:    discovery.Probe,
		HasARP: func(ctx context.Context, host string) bool {
			_, err := discovery.CachedMAC(ctx, host)
			return err == nil
		},
	}
}

func openTV(t store.TV) (Device, error) {
	if t.Family != store.FamilyLGWebOS {
		return nil, fmt.Errorf("TV family %q is not supported", t.Family)
	}
	return lgwebos.New(t.Host, t.MAC, t.Key), nil
}

// New returns the homie-tv MCP server with every tool registered.
func New(env Env, version string) *mcp.Server {
	s := pluginkit.New(pluginkit.Plugin{
		ID: "tv", Name: "homie-tv", Title: "TV", Version: version, Instructions: instructions,
	})
	h := &handlers{env: env, pins: map[string]*pending{}}

	// Assistant tools.
	mcp.AddTool(s, ru(pluginkit.Inventory(&mcp.Tool{
		Name:        "tv_list",
		Title:       "List TVs",
		Description: "Lists the TVs at home with their id, name and power state (on, off or offline).",
		InputSchema: object(nil),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}), "Телевизоры", "Все телевизоры дома и включены ли они.", nil), h.list)
	mcp.AddTool(s, ru(pluginkit.Timeout(&mcp.Tool{
		Name:        "tv_power_on",
		Title:       "Turn TV on",
		Description: "Turns a TV on and waits until it is up, which can take up to 40 seconds.",
		InputSchema: object(map[string]any{"tv": tvProp}),
		Annotations: command(),
	}, time.Minute), "Включить телевизор", "Включение может занять до 40 секунд.", tvLabel), h.powerOn)
	mcp.AddTool(s, ru(&mcp.Tool{
		Name:        "tv_power_off",
		Title:       "Turn TV off",
		Description: "Turns a TV off (standby).",
		InputSchema: object(map[string]any{"tv": tvProp}),
		Annotations: command(),
	}, "Выключить телевизор", "Телевизор перейдёт в режим ожидания.", tvLabel), h.powerOff)
	mcp.AddTool(s, ru(&mcp.Tool{
		Name:        "tv_set_volume",
		Title:       "Set TV volume",
		Description: "Sets the volume of a TV's own speakers, in percent from 0 (silent) to 100 (loudest).",
		InputSchema: object(map[string]any{
			"tv": tvProp,
			"percent": map[string]any{
				"type": "integer", "minimum": 0, "maximum": 100, "description": "Volume in percent, 0 to 100.",
			},
		}, "percent"),
		Annotations: command(),
	}, "Громкость", "Громкость динамиков телевизора, от 0 до 100 %.",
		map[string]string{"tv": "Телевизор", "percent": "Громкость, %"}), h.setVolume)
	mcp.AddTool(s, ru(&mcp.Tool{
		Name:        "tv_set_input",
		Title:       "Switch TV input",
		Description: "Switches a TV to live TV (\"tv\") or to an HDMI port (\"hdmi1\" to \"hdmi4\").",
		InputSchema: object(map[string]any{
			"tv": tvProp,
			"input": map[string]any{
				"type": "string", "enum": []string{"tv", "hdmi1", "hdmi2", "hdmi3", "hdmi4"},
				"description": "The source: tv for live TV, or hdmi1..hdmi4.",
			},
		}, "input"),
		Annotations: command(),
	}, "Источник", "Эфирное ТВ или один из входов HDMI.",
		map[string]string{"tv": "Телевизор", "input": "Источник"}), h.setInput)

	mcp.AddTool(s, ru(pluginkit.Timeout(&mcp.Tool{
		Name:  "tv_screenshot",
		Title: "Take a TV screenshot",
		Description: "Takes a picture of what a TV shows now, as an image. Use it to see which app or screen is up, " +
			"including a console on an HDMI input. The picture can come out black when the content is copy-" +
			"protected (HDCP); the answer says so. The TV must be on.",
		InputSchema: object(map[string]any{"tv": tvProp}),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, time.Minute), "Скриншот телевизора",
		"Картинка с экрана телевизора. Защищённое содержимое (HDCP) может дать чёрный кадр. Телевизор должен быть включён.",
		tvLabel), h.screenshot)

	// Admin tools.
	mcp.AddTool(s, ru(pluginkit.Admin(pluginkit.Timeout(&mcp.Tool{
		Name:        "tv_discover",
		Title:       "Find TVs",
		Description: "Searches the home network for LG webOS TVs that are switched on; takes up to 10 seconds.",
		InputSchema: object(nil),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, 30*time.Second)), "Найти телевизоры", "Ищет включённые телевизоры LG в домашней сети. Это займёт до 10 секунд.",
		nil), h.discover)
	mcp.AddTool(s, ru(pluginkit.Admin(&mcp.Tool{
		Name:  "tv_add",
		Title: "Add a TV",
		Description: "Adds the LG webOS TV at an IPv4 address and reads its model and MAC address. " +
			"The TV must be on. Pair it afterwards with tv_pair or tv_pair_code.",
		InputSchema: object(map[string]any{
			"host": map[string]any{"type": "string", "description": "The TV's IPv4 address, e.g. 192.0.2.20."},
			"name": map[string]any{"type": "string", "description": "What people call the TV, e.g. Living room TV."},
			"id": map[string]any{
				"type": "string", "pattern": idPattern,
				"description": "Short id: lowercase letters, digits and dashes. Default: tv, tv-2, ...",
			},
		}, "host"),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)},
	}), "Добавить телевизор", "Телевизор LG по его IP-адресу. Он должен быть включён.",
		map[string]string{"host": "IP-адрес", "name": "Название", "id": "Короткое имя"}), h.add)
	mcp.AddTool(s, ru(pluginkit.Admin(pluginkit.Timeout(&mcp.Tool{
		Name:  "tv_pair",
		Title: "Pair a TV",
		Description: "Pairs with a TV that is on: the TV shows a prompt, and someone must press OK on the TV remote " +
			"within 2 minutes. Tell the user to do that before calling. Without a remote, use tv_pair_code.",
		InputSchema: object(map[string]any{"tv": tvRequired}, "tv"),
		Annotations: command(),
	}, 3*time.Minute)), "Подключить кнопкой OK",
		"На экране появится запрос — нажмите OK на пульте в течение 2 минут. Нет пульта — «Подключить по коду».",
		tvLabel), h.pair)
	mcp.AddTool(s, ru(pluginkit.Admin(pluginkit.Timeout(&mcp.Tool{
		Name:  "tv_pair_code",
		Title: "Pair a TV with a code",
		Description: "Pairs without a remote: the TV, which must be on, shows a code on its screen, and the Homie " +
			"admin asks for it in the same window. Needs the admin: it cannot ask anywhere else.",
		InputSchema: object(map[string]any{"tv": tvRequired}, "tv"),
		Annotations: command(),
	}, 3*time.Minute)), "Подключить по коду", "Телевизор покажет код на экране — введите его здесь же.",
		tvLabel), h.pairCode)
	mcp.AddTool(s, ru(pluginkit.Admin(&mcp.Tool{
		Name:        "tv_remove",
		Title:       "Remove a TV",
		Description: "Forgets a TV and its pairing.",
		InputSchema: object(map[string]any{"tv": tvRequired}, "tv"),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true},
	}), "Удалить телевизор", "Телевизор пропадёт из списка, подключение забудется.", tvLabel), h.remove)
	mcp.AddTool(s, ru(pluginkit.Admin(&mcp.Tool{
		Name:        "tv_rename",
		Title:       "Rename a TV",
		Description: "Gives a TV a new name; its id stays the same.",
		InputSchema: object(map[string]any{
			"tv":   tvRequired,
			"name": map[string]any{"type": "string", "minLength": 1, "description": "The new name."},
		}, "tv", "name"),
		Annotations: command(),
	}), "Переименовать телевизор", "Новое название для телевизора.",
		map[string]string{"tv": "Телевизор", "name": "Новое название"}), h.rename)
	return s
}

// tvLabel is the Russian label of the tv argument.
var tvLabel = map[string]string{"tv": "Телевизор"}

// ru adds the Russian texts the Homie admin shows; assistants keep the English ones.
func ru(t *mcp.Tool, title, description string, labels map[string]string) *mcp.Tool {
	return pluginkit.I18n(t, "ru", pluginkit.Text{Title: title, Description: description, Properties: labels})
}

const idPattern = `^[a-z][a-z0-9-]{0,31}$`

var idRe = regexp.MustCompile(idPattern)

// The tv argument names a TV from tv_list (the inventory), so the admin shows a TV picker for it.
var (
	tvProp = pluginkit.InventoryRef(map[string]any{
		"type":        "string",
		"description": "The TV's id or name, as tv_list shows it. Leave it out when only one TV is set up.",
	})
	tvRequired = pluginkit.InventoryRef(map[string]any{"type": "string", "description": "The TV's id or name, as tv_list shows it."})
)

func object(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// command annotates a tool that changes a TV's state and can safely run twice.
func command() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true}
}

type (
	noArgs    struct{}
	targetArg struct {
		TV string `json:"tv,omitempty"`
	}
	volumeArgs struct {
		TV      string `json:"tv,omitempty"`
		Percent int    `json:"percent"`
	}
	inputArgs struct {
		TV    string `json:"tv,omitempty"`
		Input string `json:"input"`
	}
	addArgs struct {
		Host string `json:"host"`
		Name string `json:"name,omitempty"`
		ID   string `json:"id,omitempty"`
	}
	renameArgs struct {
		TV   string `json:"tv"`
		Name string `json:"name"`
	}
)

// Item is one entry of the inventory (tv_list).
type Item struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Subtitle string `json:"subtitle,omitempty"`
	State    string `json:"state"`
}

// Found is one TV that tv_discover saw on the network.
type Found struct {
	Host  string `json:"host"`
	Name  string `json:"name,omitempty"`
	Model string `json:"model,omitempty"`
	MAC   string `json:"mac,omitempty"`
	Added string `json:"added,omitempty"` // the id it is set up under, if any
}

// Info is a configured TV as the admin tools return it; the pairing key never leaves the store.
type Info struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Host   string `json:"host"`
	MAC    string `json:"mac"`
	Model  string `json:"model,omitempty"`
	Paired bool   `json:"paired"`
}

func info(t store.TV) Info {
	return Info{ID: t.ID, Name: t.Name, Host: t.Host, MAC: t.MAC, Model: t.Model, Paired: t.Key != ""}
}

type handlers struct {
	env Env
	mu  sync.Mutex // serializes the admin tools that change the store

	pinMu sync.Mutex
	pins  map[string]*pending // by pairing id (the question's state): the pairings with a code that wait for it
}

// pending is a pairing with a code that waits for its code.
type pending struct {
	tv    string // the TV's id
	s     tv.PINSession
	timer *time.Timer // ends the pairing after pinTTL
}

type result = *mcp.CallToolResult

// done is a successful result: text for people, and data, which carries the same text as "message" because the hub's
// REST façade gives assistant Sites only the structured content.
func done(text string, data map[string]any) (result, any, error) {
	data["message"] = text
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, data, nil
}

func failed(format string, a ...any) (result, any, error) {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(format, a...)}},
	}, nil, nil
}

func (h *handlers) list(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (result, any, error) {
	tvs, err := h.env.Store.List()
	if err != nil {
		return failed("Could not read the TV list: %v.", err)
	}
	items := make([]Item, len(tvs))
	var wg sync.WaitGroup
	for i, t := range tvs {
		wg.Go(func() {
			items[i] = Item{ID: t.ID, Name: t.Name, Subtitle: subtitle(t), State: h.state(ctx, t)}
		})
	}
	wg.Wait()
	if len(items) == 0 {
		return done("No TV is set up yet. Add one in the Homie admin.", map[string]any{"items": items})
	}
	lines := make([]string, len(items))
	for i, it := range items {
		lines[i] = fmt.Sprintf("%s (%s) is %s.", it.Name, it.ID, it.State)
	}
	return done(strings.Join(lines, "\n"), map[string]any{"items": items})
}

func subtitle(t store.TV) string {
	parts := []string{}
	if t.Model != "" {
		parts = append(parts, t.Model)
	}
	parts = append(parts, t.Host)
	if t.Key == "" {
		parts = append(parts, "not paired")
	}
	return strings.Join(parts, " · ")
}

// state is "on" when the TV says it is on, "off" when it answers but is in standby or when only its network card
// still answers ARP (deeper standby), and "offline" otherwise.
func (h *handlers) state(ctx context.Context, t store.TV) string {
	d, err := h.env.Open(t)
	if err != nil {
		return "offline"
	}
	probe, cancel := context.WithTimeout(ctx, stateProbe)
	defer cancel()
	on, err := d.IsOn(probe)
	switch {
	case err == nil && on:
		return "on"
	case err == nil, h.env.HasARP(ctx, t.Host): // it answers in standby; or only its network card answers
		return "off"
	default:
		return "offline"
	}
}

// pick finds the TV a call is about. ref is an id or a name; it may be empty when only
// one TV is set up. On failure it returns the tool result to send back.
func (h *handlers) pick(ref string) (store.TV, result) {
	tvs, err := h.env.Store.List()
	if err != nil {
		r, _, _ := failed("Could not read the TV list: %v.", err)
		return store.TV{}, r
	}
	if len(tvs) == 0 {
		r, _, _ := failed("No TV is set up yet. Add one in the Homie admin.")
		return store.TV{}, r
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		if len(tvs) == 1 {
			return tvs[0], nil
		}
		r, _, _ := failed("Which TV? Set tv to one of: %s.", known(tvs))
		return store.TV{}, r
	}
	if t, ok := match(tvs, ref); ok {
		return t, nil
	}
	r, _, _ := failed("There is no TV %q. Set tv to one of: %s.", ref, known(tvs))
	return store.TV{}, r
}

func match(tvs []store.TV, ref string) (store.TV, bool) {
	for _, t := range tvs {
		if t.ID == ref {
			return t, true
		}
	}
	for _, t := range tvs {
		if strings.EqualFold(t.Name, ref) {
			return t, true
		}
	}
	return store.TV{}, false
}

func known(tvs []store.TV) string {
	names := make([]string, len(tvs))
	for i, t := range tvs {
		names[i] = fmt.Sprintf("%q (%s)", t.ID, t.Name)
	}
	return strings.Join(names, ", ")
}

// run opens the TV picked by ref and runs one command on it. A failure is returned as
// the result to send back; explain words the command's own error.
func (h *handlers) run(ctx context.Context, ref string, cmd func(context.Context, Device) error,
	explain func(store.TV, error) result,
) (store.TV, result) {
	t, r := h.pick(ref)
	if r != nil {
		return t, r
	}
	d, err := h.env.Open(t)
	if err != nil {
		r, _, _ := failed("%s cannot be controlled: %v.", t.Name, err)
		return t, r
	}
	if err := cmd(ctx, d); err != nil {
		return t, explain(t, err)
	}
	return t, nil
}

// explain turns a command error into a result that says what to do.
func explain(t store.TV, err error) result {
	var r result
	switch {
	case errors.Is(err, tv.ErrNotPaired):
		r, _, _ = failed("%s is not paired with Homie yet. Pair it in the Homie admin, then try again.", t.Name)
	case errors.Is(err, tv.ErrUnreachable):
		r, _, _ = failed("%s is off or not on the network. Turn it on first, then try again.", t.Name)
	default:
		r, _, _ = failed("%s did not do it: %v.", t.Name, err)
	}
	return r
}

func (h *handlers) powerOn(ctx context.Context, _ *mcp.CallToolRequest, in targetArg) (result, any, error) {
	t, r := h.run(ctx, in.TV, func(ctx context.Context, d Device) error { return d.PowerOn(ctx) }, explainWake)
	if r != nil {
		return r, nil, nil
	}
	return done(t.Name+" is on.", map[string]any{"tv": t.ID, "state": "on"})
}

// explainWake words a failed PowerOn, which needs no pairing, only the MAC.
func explainWake(t store.TV, err error) result {
	if !errors.Is(err, tv.ErrUnreachable) {
		return explain(t, err)
	}
	r, _, _ := failed("%s did not wake up. Check that Mobile TV On → Turn on via Wi-Fi is enabled in the TV "+
		"settings, or turn it on with the remote.", t.Name)
	return r
}

func (h *handlers) powerOff(ctx context.Context, _ *mcp.CallToolRequest, in targetArg) (result, any, error) {
	t, r := h.run(ctx, in.TV, func(ctx context.Context, d Device) error { return d.PowerOff(ctx) }, explain)
	if r != nil {
		return r, nil, nil
	}
	return done(t.Name+" is off.", map[string]any{"tv": t.ID, "state": "off"})
}

func (h *handlers) setVolume(ctx context.Context, _ *mcp.CallToolRequest, in volumeArgs) (result, any, error) {
	if in.Percent < 0 || in.Percent > 100 {
		return failed("The volume must be 0 to 100, not %d.", in.Percent)
	}
	t, r := h.run(ctx, in.TV, func(ctx context.Context, d Device) error { return d.SetVolume(ctx, in.Percent) }, explain)
	if r != nil {
		return r, nil, nil
	}
	return done(fmt.Sprintf("%s volume is %d%%.", t.Name, in.Percent), map[string]any{"tv": t.ID, "volume": in.Percent})
}

func (h *handlers) setInput(ctx context.Context, _ *mcp.CallToolRequest, in inputArgs) (result, any, error) {
	src, err := tv.ParseInput(in.Input)
	if err != nil {
		return failed("Unknown input %q: use tv or hdmi1 to hdmi4.", in.Input)
	}
	t, r := h.run(ctx, in.TV, func(ctx context.Context, d Device) error { return d.SetInput(ctx, src) }, explain)
	if r != nil {
		return r, nil, nil
	}
	label := "live TV"
	if n, ok := src.HDMIPort(); ok {
		label = fmt.Sprintf("HDMI %d", n)
	}
	return done(fmt.Sprintf("%s is on %s.", t.Name, label), map[string]any{"tv": t.ID, "input": string(src)})
}

func (h *handlers) screenshot(ctx context.Context, _ *mcp.CallToolRequest, in targetArg) (result, any, error) {
	var shot tv.Screenshot
	t, r := h.run(ctx, in.TV, func(ctx context.Context, d Device) (err error) {
		shot, err = d.Screenshot(ctx)
		return err
	}, explainScreenshot)
	if r != nil {
		return r, nil, nil
	}
	text := fmt.Sprintf("Screenshot of %s: %dx%d, %d KB.", t.Name, shot.Width, shot.Height, (len(shot.Data)+1023)/1024)
	if shot.Black {
		text = fmt.Sprintf("Screenshot of %s: %dx%d, but it is black (capture modes tried: %s). Either the TV shows "+
			"nothing (no signal, the source is asleep) or it withholds the picture because the content is "+
			"copy-protected (HDCP), as with some consoles, streaming apps and players on HDMI.",
			t.Name, shot.Width, shot.Height, strings.Join(shot.Tried, ", "))
	}
	res := &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.ImageContent{Data: shot.Data, MIMEType: shot.MIME},
		&mcp.TextContent{Text: text},
	}}
	return res, map[string]any{
		"message": text, "tv": t.ID, "width": shot.Width, "height": shot.Height, "bytes": len(shot.Data),
		"mime": shot.MIME, "method": shot.Method, "tried": shot.Tried, "black": shot.Black,
	}, nil
}

// explainScreenshot words a failed screenshot: what the TV said, and what to do about it.
func explainScreenshot(t store.TV, err error) result {
	var r result
	switch {
	case errors.Is(err, tv.ErrScreenshotNotPermitted):
		r, _, _ = failed("%s does not allow screenshots for this pairing. Re-pair the TV in the Homie admin to allow "+
			"screenshots (remove it, add it again and pair it, so the TV issues a new key). Some newer LG firmware "+
			"(webOS 6 and later) blocks the call for outside apps altogether, and then re-pairing does not help.", t.Name)
	case errors.Is(err, tv.ErrScreenshotUnsupported):
		r, _, _ = failed("%s has no screenshot call in its firmware, so it cannot be done on this TV.", t.Name)
	case errors.Is(err, tv.ErrScreenshotRefused):
		r, _, _ = failed("%s refused to take the screenshot (%v). The TV withholds the picture of some sources, "+
			"for example copy-protected content on HDMI; try again on another input or app.", t.Name, err)
	default:
		return explain(t, err)
	}
	return r
}

func (h *handlers) discover(ctx context.Context, req *mcp.CallToolRequest, _ noArgs) (result, any, error) {
	progress(ctx, req, "Looking for TVs on the home network", "Ищу телевизоры в домашней сети")
	devs, err := h.env.Discover(ctx)
	if err != nil {
		return failed("The network search failed: %v.", err)
	}
	tvs, err := h.env.Store.List()
	if err != nil {
		return failed("Could not read the TV list: %v.", err)
	}
	found := make([]Found, len(devs))
	lines := make([]string, len(devs))
	for i, d := range devs {
		found[i] = Found{Host: d.Host, Name: d.Name, Model: d.Model, MAC: d.MAC}
		for _, t := range tvs {
			if t.Host == d.Host {
				found[i].Added = t.ID
			}
		}
		lines[i] = fmt.Sprintf("%s at %s", orDefault(d.Name, "LG webOS TV"), d.Host)
		if d.Model != "" {
			lines[i] += " (" + d.Model + ")"
		}
		if found[i].Added != "" {
			lines[i] += ", already added as " + found[i].Added
		}
	}
	data := map[string]any{"tvs": found}
	if len(found) == 0 {
		return done("No LG webOS TV answered. Make sure the TV is on and on the same network as this computer.", data)
	}
	return done(fmt.Sprintf("Found %d TV(s): %s.", len(found), strings.Join(lines, "; ")), data)
}

func (h *handlers) add(ctx context.Context, _ *mcp.CallToolRequest, in addArgs) (result, any, error) {
	host := strings.TrimSpace(in.Host)
	in.Name = strings.TrimSpace(in.Name)
	if in.ID != "" && !idRe.MatchString(in.ID) {
		return failed("The id %q is not valid: use lowercase letters, digits and dashes, starting with a letter.", in.ID)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	tvs, err := h.env.Store.List()
	if err != nil {
		return failed("Could not read the TV list: %v.", err)
	}
	for _, t := range tvs {
		if t.Host == host {
			return failed("The TV at %s is already added as %q (%s).", host, t.ID, t.Name)
		}
	}
	d, err := h.env.Probe(ctx, host)
	if err != nil {
		return failed("No LG webOS TV answered at %s. Turn the TV on, check the address and try again.", host)
	}
	// Without a MAC address from the ARP table the TV is added all the same: it says its address when it pairs.
	name := in.Name
	if name == "" {
		name = orDefault(strings.TrimSpace(strings.TrimPrefix(d.Name, "[LG]")), "TV")
	}
	if _, taken := match(tvs, name); taken {
		return failed("Another TV is already called %q. Pass a different name.", name)
	}
	id := in.ID
	if id == "" {
		id = freeID(tvs, "tv")
	} else if _, taken := match(tvs, id); taken {
		return failed("The id %q is taken. Pass a different id.", id)
	}
	t := store.TV{ID: id, Name: name, Family: store.FamilyLGWebOS, Host: d.Host, MAC: d.MAC, Model: d.Model}
	if err := h.env.Store.Add(t); err != nil {
		return failed("Could not save the TV: %v.", err)
	}
	text := fmt.Sprintf("Added %s (id %s) at %s. Pair it next: with tv_pair and the OK button on the remote, "+
		"or with tv_pair_code and the code the TV shows.", t.Name, t.ID, t.Host)
	if t.MAC == "" {
		text += " Its MAC address, which turning it on needs, is read when it pairs."
	}
	return done(text, map[string]any{"tv": info(t)})
}

func freeID(tvs []store.TV, base string) string {
	id := base
	for n := 2; ; n++ {
		if _, taken := match(tvs, id); !taken {
			return id
		}
		id = fmt.Sprintf("%s-%d", base, n)
	}
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (h *handlers) pair(ctx context.Context, req *mcp.CallToolRequest, in targetArg) (result, any, error) {
	t, r := h.pick(in.TV)
	if r != nil {
		return r, nil, nil
	}
	d, err := h.env.Open(t)
	if err != nil {
		return failed("%s cannot be paired: %v.", t.Name, err)
	}
	// The TV shows its prompt as soon as Pair asks; the admin shows this until the result.
	progress(ctx, req, "Press OK on the TV remote", "Нажмите OK на пульте телевизора")
	key, err := d.Pair(ctx)
	switch {
	case errors.Is(err, tv.ErrUnreachable):
		return failed("%s is off or not on the network. Turn it on, then run tv_pair again.", t.Name)
	case err != nil:
		return failed("%s was not paired: nobody accepted the prompt on the TV (%v). Run tv_pair again and press "+
			"OK on the TV remote when the prompt appears.", t.Name, err)
	}
	return h.savePairing(ctx, t, key)
}

// pairCode pairs without a remote, in one call that asks (pluginkit.Ask): the first round makes the TV show its code
// and asks the person for it; the round after sends the code. A code the TV turns down is asked for again. A pairing
// waits for its code at most pinTTL, and a new pairing of the same TV ends the one before.
func (h *handlers) pairCode(ctx context.Context, req *mcp.CallToolRequest, in targetArg) (result, any, error) {
	t, r := h.pick(in.TV)
	if r != nil {
		return r, nil, nil
	}
	if reply, ok := pluginkit.Answer(req, codeKey); ok {
		return h.enterCode(ctx, t, pluginkit.State(req), reply)
	}
	d, err := h.env.Open(t)
	if err != nil {
		return failed("%s cannot be paired: %v.", t.Name, err)
	}
	h.pinMu.Lock()
	defer h.pinMu.Unlock()
	for id, p := range h.pins {
		if p.tv == t.ID {
			h.endPINLocked(id)
		}
	}
	key, s, err := d.StartPINPairing(ctx)
	switch {
	case errors.Is(err, tv.ErrUnreachable):
		return failed("%s is off or not on the network. Turn it on, then pair it again.", t.Name)
	case err != nil:
		return failed("%s could not show a pairing code (%v). Pair it with tv_pair and the OK button on the remote.",
			t.Name, err)
	case s == nil: // the TV still knew Homie: no code needed
		return h.savePairing(ctx, t, key)
	}
	id := "p_" + rand.Text()
	p := &pending{tv: t.ID, s: s}
	p.timer = time.AfterFunc(pinTTL, func() {
		h.pinMu.Lock()
		defer h.pinMu.Unlock()
		if h.pins[id] == p {
			h.endPINLocked(id)
		}
	})
	h.pins[id] = p
	return pluginkit.Ask(codeKey, codeQuestion(t, ""), id), nil, nil
}

// enterCode is a later round of pairCode: the person's reply to the code question of the pairing id.
func (h *handlers) enterCode(ctx context.Context, t store.TV, id string, reply pluginkit.Reply) (result, any, error) {
	h.pinMu.Lock()
	p := h.pins[id]
	h.pinMu.Unlock()
	if p == nil || p.tv != t.ID {
		return failed("The pairing of %s has ended: a code is valid for 2 minutes. Pair it again for a new code.", t.Name)
	}
	if !reply.Accepted() {
		h.endPIN(id, p)
		return failed("Pairing %s with a code was cancelled; it is not paired.", t.Name)
	}
	code := strings.Join(strings.Fields(reply.String(codeField)), "")
	key, err := p.s.Submit(ctx, code)
	if errors.Is(err, tv.ErrWrongPIN) {
		return pluginkit.Ask(codeKey, codeQuestion(t, code), id), nil, nil
	}
	h.endPIN(id, p)
	if err != nil {
		return failed("%s was not paired (%v). Pair it again for a new code.", t.Name, err)
	}
	return h.savePairing(ctx, t, key)
}

// codeQuestion asks for the code the TV shows; wrong is the code it turned down the round before, if any.
func codeQuestion(t store.TV, wrong string) pluginkit.Question {
	msg := fmt.Sprintf("Enter the code %s shows on its screen.", t.Name)
	ru := fmt.Sprintf("Введите код с экрана телевизора «%s».", t.Name)
	if wrong != "" {
		msg = fmt.Sprintf("%s did not accept the code %s. Check the code on the TV screen and enter it again.", t.Name, wrong)
		ru = fmt.Sprintf("Телевизор «%s» не принял код %s. Проверьте код на экране и введите его ещё раз.", t.Name, wrong)
	}
	return pluginkit.Question{
		Message: msg,
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{codeField: map[string]any{"type": "string", "title": "Code", "minLength": 1, "maxLength": 16}},
			"required":   []string{codeField},
		},
		I18n: map[string]pluginkit.QuestionText{"ru": {Message: ru, Properties: map[string]string{codeField: "Код с экрана"}}},
	}
}

// endPIN ends the pairing id if it is still p.
func (h *handlers) endPIN(id string, p *pending) {
	h.pinMu.Lock()
	defer h.pinMu.Unlock()
	if h.pins[id] == p {
		h.endPINLocked(id)
	}
}

// endPINLocked ends the pairing id, if it waits. The caller holds pinMu.
func (h *handlers) endPINLocked(id string) {
	if p := h.pins[id]; p != nil {
		p.timer.Stop()
		p.s.Close()
		delete(h.pins, id)
	}
}

// savePairing stores the key a TV issued, and the MAC address the TV reports for itself, which turning it on needs.
// When the TV does not say, the address from tv_add stays; when it gives both of its addresses, the one from tv_add
// tells which interface it is on.
func (h *handlers) savePairing(ctx context.Context, t store.TV, key string) (result, any, error) {
	mac := h.reportedMAC(ctx, t, key)
	if t.MAC != "" && slices.Contains(strings.Split(mac, ","), t.MAC) {
		mac = t.MAC
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t, err := h.env.Store.Update(t.ID, func(x *store.TV) {
		x.Key = key
		if mac != "" {
			x.MAC = mac
		}
	})
	if err != nil {
		return failed("%s accepted the pairing, but it could not be saved: %v.", t.Name, err)
	}
	text := fmt.Sprintf("Paired with %s.", t.Name)
	if t.MAC == "" {
		text += " It did not say its MAC address, so it cannot be turned on from standby yet; pair it again to retry."
	}
	return done(text, map[string]any{"tv": info(t)})
}

// reportedMAC asks the TV, paired with key, for its MAC address; "" when it cannot say.
func (h *handlers) reportedMAC(ctx context.Context, t store.TV, key string) string {
	t.Key = key
	d, err := h.env.Open(t)
	if err != nil {
		return ""
	}
	mac, err := d.MAC(ctx)
	if err != nil {
		return ""
	}
	return mac
}

// progress tells the admin what a long call is doing, when it asked for progress. A lost report is no reason to fail
// the call, so its error is ignored.
func progress(ctx context.Context, req *mcp.CallToolRequest, message, ruMessage string) {
	_ = pluginkit.Progress(ctx, req, 1, 0, message, map[string]string{"ru": ruMessage})
}

func (h *handlers) remove(_ context.Context, _ *mcp.CallToolRequest, in targetArg) (result, any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, r := h.pick(in.TV)
	if r != nil {
		return r, nil, nil
	}
	if err := h.env.Store.Remove(t.ID); err != nil {
		return failed("Could not remove %s: %v.", t.Name, err)
	}
	return done(fmt.Sprintf("Removed %s.", t.Name), map[string]any{"removed": t.ID})
}

func (h *handlers) rename(_ context.Context, _ *mcp.CallToolRequest, in renameArgs) (result, any, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return failed("The new name is empty.")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t, r := h.pick(in.TV)
	if r != nil {
		return r, nil, nil
	}
	tvs, err := h.env.Store.List()
	if err != nil {
		return failed("Could not read the TV list: %v.", err)
	}
	if other, taken := match(tvs, name); taken && other.ID != t.ID {
		return failed("Another TV is already called %q.", name)
	}
	old := t.Name
	t, err = h.env.Store.Update(t.ID, func(x *store.TV) { x.Name = name })
	if err != nil {
		return failed("Could not rename %s: %v.", old, err)
	}
	return done(fmt.Sprintf("Renamed %s to %s.", old, t.Name), map[string]any{"tv": info(t)})
}
