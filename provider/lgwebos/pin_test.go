package lgwebos

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/devXpro/homie-tv/tv"
)

func TestPINPairing(t *testing.T) {
	for _, registeredFirst := range []bool{false, true} {
		f, addr := newFakeTV(t)
		f.registeredFirst = registeredFirst
		key, s, err := testTV(addr, "").StartPINPairing(t.Context())
		if err != nil || key != "" || s == nil {
			t.Fatalf("StartPINPairing() = %q, %v, %v; want a session", key, s, err)
		}
		if n := f.codes.Load(); n != 1 {
			t.Errorf("code shown %d times, want 1", n)
		}
		got, err := s.Submit(t.Context(), "12345678")
		if err != nil || got != "new-key" {
			t.Fatalf("Submit() = %q, %v; want new-key (registered first: %v)", got, err, registeredFirst)
		}
		if req := <-f.requests; req.URI != "ssap://pairing/setPin" || string(req.Payload) != `{"pin":"12345678"}` {
			t.Errorf("request %s %s", req.URI, req.Payload)
		}
		if n := f.prompts.Load(); n != 0 {
			t.Errorf("the OK prompt was shown %d times", n)
		}
		select { // a paired session hangs up
		case <-f.hangups:
		case <-time.After(5 * time.Second):
			t.Error("the session did not hang up after pairing")
		}
		s.Close() // twice is fine
	}
}

func TestPINPairingKnownKey(t *testing.T) {
	f, addr := newFakeTV(t)
	key, s, err := testTV(addr, "good-key").StartPINPairing(t.Context())
	if err != nil || key != "good-key" || s != nil {
		t.Fatalf("StartPINPairing() = %q, %v, %v; want the known key and no session", key, s, err)
	}
	if n := f.codes.Load(); n != 0 {
		t.Errorf("a known key showed a code %d times", n)
	}
}

func TestPINPairingWrongCode(t *testing.T) {
	t.Run("retry", func(t *testing.T) {
		_, addr := newFakeTV(t)
		_, s, err := testTV(addr, "").StartPINPairing(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.Submit(t.Context(), "00000000"); !errors.Is(err, tv.ErrWrongPIN) {
			t.Fatalf("Submit(wrong) = %v, want ErrWrongPIN", err)
		}
		if got, err := s.Submit(t.Context(), "12345678"); err != nil || got != "new-key" {
			t.Fatalf("Submit(right) after a wrong code = %q, %v", got, err)
		}
	})
	t.Run("ends the pairing", func(t *testing.T) {
		f, addr := newFakeTV(t)
		f.wrongPINEnds = true
		_, s, err := testTV(addr, "").StartPINPairing(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.Submit(t.Context(), "00000000"); !errors.Is(err, tv.ErrPairingEnded) {
			t.Fatalf("Submit(wrong) = %v, want ErrPairingEnded", err)
		}
		if _, err := s.Submit(t.Context(), "12345678"); !errors.Is(err, tv.ErrPairingEnded) {
			t.Fatalf("Submit after the end = %v, want ErrPairingEnded", err)
		}
	})
}

func TestPINPairingRefused(t *testing.T) {
	f, addr := newFakeTV(t)
	f.pinAsPrompt = true
	f.holdPrompt = true
	if _, s, err := testTV(addr, "").StartPINPairing(t.Context()); err == nil || s != nil || !strings.Contains(err.Error(), "OK prompt") {
		t.Fatalf("StartPINPairing() = %v, %v; want the OK-prompt error", s, err)
	}
}

func TestPINSessionEnds(t *testing.T) {
	t.Run("close", func(t *testing.T) {
		_, addr := newFakeTV(t)
		_, s, err := testTV(addr, "").StartPINPairing(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		if _, err := s.Submit(t.Context(), "12345678"); !errors.Is(err, tv.ErrPairingEnded) {
			t.Fatalf("Submit after Close = %v, want ErrPairingEnded", err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		f, addr := newFakeTV(t)
		d := testTV(addr, "")
		d.pairTimeout = 50 * time.Millisecond
		_, s, err := d.StartPINPairing(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-f.hangups:
		case <-time.After(5 * time.Second):
			t.Fatal("the session did not hang up after pairTimeout")
		}
		if _, err := s.Submit(t.Context(), "12345678"); !errors.Is(err, tv.ErrPairingEnded) {
			t.Fatalf("Submit after the timeout = %v, want ErrPairingEnded", err)
		}
	})
}

// TestPowerOnWakesBoth: with two addresses stored, the TV wakes on the second one too.
func TestPowerOnWakesBoth(t *testing.T) {
	f, addr := newFakeTV(t)
	f.asleep.Store(true)
	d := testTV(addr, "")
	d.mac = "02:00:00:00:00:0a, " + testMAC
	listener := wolListener(t, func() { f.asleep.Store(false) }) // answers only testMAC's packet
	d.wakeTo = func(string) []string { return []string{listener} }
	if err := d.PowerOn(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMAC(t *testing.T) {
	const (
		wired = `{"returnValue":true,"wiredInfo":{"macAddress":"02:00:00:00:00:0a"}}`
		both  = `{"returnValue":true,"wiredInfo":{"macAddress":"02:00:00:00:00:0A"},"wifiInfo":{"macAddress":"02:00:00:00:00:0b"}}`
		wifi  = `{"returnValue":true,"wifiInfo":{"macAddress":"02:00:00:00:00:0b"},"wiredInfo":{"macAddress":"00:00:00:00:00:00"}}`
	)
	tests := []struct {
		name, info, status, want string
	}{
		{"the interface with the TV's address", both,
			`{"returnValue":true,"wired":{"state":"connected","ipAddress":"192.0.2.9"},"wifi":{"state":"connected","ipAddress":"127.0.0.1"}}`,
			"02:00:00:00:00:0b"},
		{"the only connected interface", both,
			`{"returnValue":true,"wired":{"state":"connected"},"wifi":{"state":"disconnected"}}`, "02:00:00:00:00:0a"},
		{"the only address, no status", wired, "", "02:00:00:00:00:0a"},
		{"a zero address does not count", wifi, "", "02:00:00:00:00:0b"},
		{"two addresses, no status: both", both, "", "02:00:00:00:00:0a,02:00:00:00:00:0b"},
		{"no address", `{"returnValue":true}`, "", ""},
		{"no getinfo", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, addr := newFakeTV(t)
			f.netInfo, f.netStatus = tt.info, tt.status
			got, err := testTV(addr, "good-key").MAC(t.Context())
			if got != tt.want || (tt.want == "") != (err != nil) {
				t.Errorf("MAC() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
	t.Run("not paired", func(t *testing.T) {
		f, addr := newFakeTV(t)
		if _, err := testTV(addr, "").MAC(t.Context()); !errors.Is(err, tv.ErrNotPaired) {
			t.Errorf("MAC() without a key = %v, want ErrNotPaired", err)
		}
		if f.hits.Load() != 0 {
			t.Error("MAC() without a key dialed the TV")
		}
	})
}
