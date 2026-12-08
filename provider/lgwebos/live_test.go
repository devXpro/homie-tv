//go:build integration

package lgwebos

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/devXpro/homie-tv/tv"
)

// TestLiveHello says hello to a real TV: read-only, no pairing, no commands. The host is
// HOMIE_TV_HOST (required). A TV that is off is skipped.
func TestLiveHello(t *testing.T) {
	host := os.Getenv("HOMIE_TV_HOST")
	if host == "" {
		t.Skip("set HOMIE_TV_HOST to the address of a TV on the LAN")
	}
	info, err := New(host, "", "").Hello(t.Context())
	if errors.Is(err, tv.ErrUnreachable) {
		t.Skipf("%s does not answer; is the TV on? (%v)", host, err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %+v", host, info)
	if info.OS != "webOS" {
		t.Errorf("deviceOS = %q, want webOS", info.OS)
	}
}

// TestLiveScreenshot takes one screenshot of a real, paired TV: read-only (the TV writes a temporary file and serves
// it), no pairing, no commands. The host is HOMIE_TV_HOST and the client key HOMIE_TV_KEY (the "key" of the TV in
// tvs.json); without both it is skipped. The result says what the TV does with the picture on its screen now: run it
// with the PlayStation on its HDMI input, once on the home screen and once in an app. It only logs the size and the
// capture method, never the key; set HOMIE_TV_SHOT_DIR to a directory to keep the picture there.
func TestLiveScreenshot(t *testing.T) {
	host, key := os.Getenv("HOMIE_TV_HOST"), os.Getenv("HOMIE_TV_KEY")
	if host == "" || key == "" {
		t.Skip("set HOMIE_TV_HOST and HOMIE_TV_KEY to a paired TV on the LAN")
	}
	shot, err := New(host, "", key).Screenshot(t.Context())
	switch {
	case errors.Is(err, tv.ErrUnreachable):
		t.Skipf("%s does not answer; is the TV on? (%v)", host, err)
	case errors.Is(err, tv.ErrScreenshotNotPermitted), errors.Is(err, tv.ErrScreenshotUnsupported),
		errors.Is(err, tv.ErrScreenshotRefused):
		t.Fatalf("the TV does not give a screenshot: %v", err)
	case err != nil:
		t.Fatal(err)
	}
	t.Logf("%s: %s %dx%d, %d bytes, method %s, tried %v, black=%v", host, shot.MIME, shot.Width, shot.Height,
		len(shot.Data), shot.Method, shot.Tried, shot.Black)
	if dir := os.Getenv("HOMIE_TV_SHOT_DIR"); dir != "" {
		ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png"}[shot.MIME]
		//nolint:gosec // the directory is the tester's own choice
		if err := os.WriteFile(filepath.Join(dir, "homie-tv-live"+ext), shot.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
