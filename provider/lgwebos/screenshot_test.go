package lgwebos

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/devXpro/homie-tv/tv"
)

func testImage(w, h int, c func(x, y int) color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c(x, y))
		}
	}
	return img
}

func jpegOf(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// colorful is a picture with something in it; black is not.
//
//nolint:gosec // test pictures: the values are made to fit a byte
func colorful(t *testing.T) []byte {
	return jpegOf(t, testImage(960, 540, func(x, y int) color.RGBA {
		return color.RGBA{R: uint8(x / 4), G: uint8(y / 3), B: uint8((x/32 + y/32) % 2 * 220), A: 255}
	}))
}

func black(t *testing.T) []byte {
	return jpegOf(t, testImage(960, 540, func(int, int) color.RGBA { return color.RGBA{A: 255} }))
}

// captures returns the payloads of the capture requests the fake got so far.
func (f *fakeTV) captures() []string {
	var got []string
	for {
		select {
		case m := <-f.requests:
			if m.URI == "ssap://"+captureURI {
				got = append(got, string(m.Payload))
			}
		default:
			return got
		}
	}
}

func TestScreenshot(t *testing.T) {
	f, addr := newFakeTV(t)
	pic := colorful(t)
	f.pictures = map[string][]byte{"DISPLAY": pic}
	got, err := testTV(addr, "good-key").Screenshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The imageUri names a host that does not exist; the picture still comes from the TV's own address.
	if !bytes.Equal(got.Data, pic) || got.MIME != "image/jpeg" || got.Width != 960 || got.Height != 540 || got.Black ||
		got.Method != "DISPLAY" || !slices.Equal(got.Tried, []string{"DISPLAY"}) {
		t.Errorf("got %s %dx%d black=%v method=%s tried=%v, same bytes=%v", got.MIME, got.Width, got.Height, got.Black,
			got.Method, got.Tried, bytes.Equal(got.Data, pic))
	}
	want := `{"path":"/tmp/homie-tv-screenshot.jpg","method":"DISPLAY","format":"JPG","width":960,"height":540}`
	if reqs := f.captures(); !slices.Equal(reqs, []string{want}) {
		t.Errorf("capture requests %v, want [%s]", reqs, want)
	}
	if n := f.prompts.Load(); n != 0 {
		t.Errorf("a known key showed the pairing prompt %d times", n)
	}
}

// A black DISPLAY capture makes Screenshot try the other methods; the first picture with something in it wins.
func TestScreenshotFallsBackFromBlack(t *testing.T) {
	f, addr := newFakeTV(t)
	pic := colorful(t)
	// SCREEN_WITH_SOURCE_VIDEO is not supported on this fake; VIDEO is the one with a picture.
	f.pictures = map[string][]byte{"DISPLAY": black(t), "VIDEO": pic, "SOURCE": pic}
	got, err := testTV(addr, "good-key").Screenshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Black || got.Method != "VIDEO" || !bytes.Equal(got.Data, pic) ||
		!slices.Equal(got.Tried, []string{"DISPLAY", "SCREEN_WITH_SOURCE_VIDEO", "VIDEO"}) {
		t.Errorf("got black=%v method=%s tried=%v", got.Black, got.Method, got.Tried)
	}
}

func TestScreenshotAllBlack(t *testing.T) {
	f, addr := newFakeTV(t)
	blank := black(t)
	f.pictures = map[string][]byte{"DISPLAY": blank, "SCREEN_WITH_SOURCE_VIDEO": blank, "VIDEO": blank, "SOURCE": blank}
	got, err := testTV(addr, "good-key").Screenshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Black || got.Method != "DISPLAY" || len(got.Data) == 0 ||
		!slices.Equal(got.Tried, []string{"DISPLAY", "SCREEN_WITH_SOURCE_VIDEO", "VIDEO", "SOURCE"}) {
		t.Errorf("got black=%v method=%s tried=%v", got.Black, got.Method, got.Tried)
	}
}

func TestScreenshotErrors(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*fakeTV)
		want  error
		calls int // capture requests the TV got
	}{
		{"no permission", func(f *fakeTV) { f.captureErr = "401 insufficient permissions" }, tv.ErrScreenshotNotPermitted, 1},
		{"no such call", func(f *fakeTV) { f.captureErr = "404 no such service or method" }, tv.ErrScreenshotUnsupported, 1},
		{"every method turned down", func(*fakeTV) {}, tv.ErrScreenshotRefused, 4},
		{"another error", func(f *fakeTV) { f.captureErr = "500 capture service crashed" }, tv.ErrScreenshotRefused, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, addr := newFakeTV(t)
			tt.setup(f)
			_, err := testTV(addr, "good-key").Screenshot(t.Context())
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if n := len(f.captures()); n != tt.calls {
				t.Errorf("the TV got %d capture requests, want %d", n, tt.calls)
			}
		})
	}
}

func TestScreenshotNeedsPairingAndATV(t *testing.T) {
	f, addr := newFakeTV(t)
	f.pictures = map[string][]byte{"DISPLAY": colorful(t)}
	if _, err := testTV(addr, "").Screenshot(t.Context()); !errors.Is(err, tv.ErrNotPaired) {
		t.Errorf("no key: err = %v, want ErrNotPaired", err)
	}
	if _, err := testTV(addr, "forgotten-key").Screenshot(t.Context()); !errors.Is(err, tv.ErrNotPaired) {
		t.Errorf("stale key: err = %v, want ErrNotPaired", err)
	}
	if n := len(f.captures()); n != 0 {
		t.Errorf("an unpaired client sent %d capture requests", n)
	}
	f.asleep.Store(true)
	if _, err := testTV(addr, "good-key").Screenshot(t.Context()); !errors.Is(err, tv.ErrUnreachable) {
		t.Errorf("TV off: err = %v, want ErrUnreachable", err)
	}
}

// webOS 4 wants a size; a firmware that rejects ours is asked again without one.
func TestScreenshotSizes(t *testing.T) {
	f, addr := newFakeTV(t)
	f.pictures = map[string][]byte{"DISPLAY": colorful(t)}
	f.rejectSize = true
	if _, err := testTV(addr, "good-key").Screenshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"path":"/tmp/homie-tv-screenshot.jpg","method":"DISPLAY","format":"JPG","width":960,"height":540}`,
		`{"path":"/tmp/homie-tv-screenshot.jpg","method":"DISPLAY","format":"JPG"}`,
	}
	if got := f.captures(); !slices.Equal(got, want) {
		t.Errorf("capture requests %v, want %v", got, want)
	}
}

//nolint:gosec // test pictures: the values are made to fit a byte
func TestScreenshotBigPNGIsShrunk(t *testing.T) {
	f, addr := newFakeTV(t)
	img := testImage(1920, 1080, func(x, y int) color.RGBA {
		return color.RGBA{R: uint8(x/8) ^ rnd(), G: uint8(y/4) ^ rnd(), B: uint8(x+y) ^ rnd(), A: 255}
	})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	f.pictures = map[string][]byte{"DISPLAY": buf.Bytes()}
	got, err := testTV(addr, "good-key").Screenshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.MIME != "image/jpeg" || got.Width != 960 || len(got.Data) > 300<<10 {
		t.Errorf("got %s %dx%d %d bytes from a %d byte PNG", got.MIME, got.Width, got.Height, len(got.Data), buf.Len())
	}
}

// rnd is a byte of noise, which keeps a PNG big.
func rnd() byte {
	var b [1]byte
	_, _ = rand.Read(b[:])
	return b[0] & 7
}

func TestScreenshotBadPictures(t *testing.T) {
	huge := make([]byte, maxImageBytes+1)
	tests := []struct {
		name string
		pic  []byte
		want string
	}{
		{"not an image", []byte("<html>no</html>"), "not a JPEG or PNG"},
		{"too big", huge, "bigger than 10 MB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, addr := newFakeTV(t)
			f.pictures = map[string][]byte{"DISPLAY": tt.pic, "SCREEN_WITH_SOURCE_VIDEO": tt.pic, "VIDEO": tt.pic, "SOURCE": tt.pic}
			_, err := testTV(addr, "good-key").Screenshot(t.Context())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want one with %q", err, tt.want)
			}
		})
	}
}

// TestScreenshotNoRedirects: a picture server that sends the client elsewhere gets no one to follow it.
func TestScreenshotNoRedirects(t *testing.T) {
	f, addr := newFakeTV(t)
	f.pictures = map[string][]byte{"DISPLAY": colorful(t)}
	var hits int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write(colorful(t))
	}))
	t.Cleanup(other.Close)
	f.shotRedirect = other.URL + "/elsewhere.jpg"
	if _, err := testTV(addr, "good-key").Screenshot(t.Context()); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Errorf("err = %v, want the 302 reported", err)
	}
	if hits != 0 {
		t.Errorf("the redirect was followed: the other server got %d requests", hits)
	}
}

// webOS 5 and later serve the picture over HTTPS with a self-signed certificate.
func TestScreenshotOverHTTPS(t *testing.T) {
	f, addr := newFakeTV(t)
	pic := colorful(t)
	f.pictures = map[string][]byte{"DISPLAY": pic}
	var served int
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		f.serve(w, r)
	}))
	t.Cleanup(secure.Close)
	f.imageBase = secure.URL
	got, err := testTV(addr, "good-key").Screenshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Data, pic) {
		t.Error("the picture did not come through")
	}
	if served != 1 {
		t.Errorf("the HTTPS server got %d requests, want 1", served)
	}
}

func TestScreenshotTimeout(t *testing.T) {
	f, addr := newFakeTV(t)
	f.pictures = map[string][]byte{"DISPLAY": colorful(t)}
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(slow.Close)
	f.imageBase = slow.URL
	d := testTV(addr, "good-key")
	d.commandTimeout = 100 * time.Millisecond
	start := time.Now()
	_, err := d.Screenshot(context.Background())
	if err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("err = %v after %v, want a quick failure", err, time.Since(start))
	}
}

func TestClassify(t *testing.T) {
	if err := classify(errors.New("plain")); errors.Is(err, tv.ErrScreenshotRefused) {
		t.Error("a connection error was taken for a refusal")
	}
	for _, text := range []string{"401 insufficient permissions", "401 Unauthorized"} {
		err := classify(&requestError{msg: "m", text: text})
		if !errors.Is(err, tv.ErrScreenshotNotPermitted) {
			t.Errorf("%q: %v", text, err)
		}
	}
}
