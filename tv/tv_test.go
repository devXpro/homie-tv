package tv

import "testing"

func TestParseInput(t *testing.T) {
	tests := []struct {
		in   string
		want Input
		ok   bool
	}{
		{"tv", InputTV, true},
		{"TV", InputTV, true},
		{"hdmi1", HDMI(1), true},
		{"HDMI 2", HDMI(2), true},
		{"hdmi-3", HDMI(3), true},
		{"hdmi_4", HDMI(4), true},
		{"hdmi0", "", false},
		{"hdmi5", "", false},
		{"hdmi+2", "", false},
		{"hdmi02", "", false},
		{"hdmi", "", false},
		{"usb", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		got, err := ParseInput(tt.in)
		if tt.ok != (err == nil) || got != tt.want {
			t.Errorf("ParseInput(%q) = %q, %v; want %q, ok=%v", tt.in, got, err, tt.want, tt.ok)
		}
	}
}

func TestHDMIPort(t *testing.T) {
	if n, ok := HDMI(2).HDMIPort(); !ok || n != 2 {
		t.Errorf("HDMI(2).HDMIPort() = %d, %v; want 2, true", n, ok)
	}
	if _, ok := InputTV.HDMIPort(); ok {
		t.Error("InputTV.HDMIPort() reported an HDMI port")
	}
}
