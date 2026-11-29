//go:build integration

package lgwebos

import (
	"errors"
	"os"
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
