//go:build integration

package discovery

import "testing"

// TestLiveDiscover runs a real, read-only SSDP search on the LAN. A TV in standby may not
// answer; then the test is skipped.
func TestLiveDiscover(t *testing.T) {
	got, err := Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Skip("no webOS TV answered; is it on?")
	}
	for _, d := range got {
		t.Logf("%s name=%q model=%q mac=%s server=%q location=%s", d.Host, d.Name, d.Model, d.MAC, d.Server, d.Location)
		if d.Model == "" || d.MAC == "" {
			t.Errorf("incomplete device %+v", d)
		}
	}
}
