// Package tv defines the brand-neutral TV interface that every provider family implements.
package tv

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// TV is one television. Each family (LG webOS, Samsung Tizen, ...) implements it
// in its own package under provider/.
type TV interface {
	// PowerOn wakes the TV and returns once it answers on the network.
	PowerOn(ctx context.Context) error
	// PowerOff puts the TV into standby.
	PowerOff(ctx context.Context) error
	// SetVolume sets the volume in percent, 0-100.
	SetVolume(ctx context.Context, percent int) error
	// SetInput switches the TV to the given source.
	SetInput(ctx context.Context, in Input) error
}

// Pairer is implemented by TVs that need a one-time pairing confirmed on the TV screen.
// Pair returns the credential the TV issued; the caller stores it and passes it
// back to the provider on later connections.
type Pairer interface {
	Pair(ctx context.Context) (string, error)
}

// PINPairer is implemented by TVs that can also pair with a code shown on the TV screen, for when no remote is at
// hand. StartPINPairing makes the TV show the code; the session's Submit sends the code the user read off the screen
// and returns the credential, as Pair does. A TV that still knows the client shows no code: StartPINPairing then
// returns the confirmed credential and no session.
type PINPairer interface {
	StartPINPairing(ctx context.Context) (key string, s PINSession, err error)
}

// PINSession is one pairing with a code in progress. It holds the connection the TV shows its code for; Close ends it
// and may be called more than once.
type PINSession interface {
	Submit(ctx context.Context, pin string) (string, error)
	Close()
}

// MACReader is implemented by TVs that report the MAC address of their network interface once paired, so that
// turning them on does not depend on reading the computer's ARP table.
type MACReader interface {
	MAC(ctx context.Context) (string, error)
}

// Screenshot is a picture of what a TV shows.
type Screenshot struct {
	Data   []byte // a JPEG or PNG
	MIME   string // image/jpeg or image/png
	Width  int
	Height int
	// Method is how the TV took it; Tried lists every method it was asked, in order.
	Method string
	Tried  []string
	// Black is true when the picture is flat black in every method tried: the TV withheld the picture (protected
	// content, HDCP), or there is none (a source that is asleep, no signal).
	Black bool
}

// Screenshotter is implemented by TVs that can hand over a picture of their screen. It changes nothing on the TV.
type Screenshotter interface {
	Screenshot(ctx context.Context) (Screenshot, error)
}

var (
	// ErrNotPaired means the TV does not know this client: it was never paired or forgot the pairing.
	ErrNotPaired = errors.New("tv is not paired")
	// ErrUnreachable means the TV did not answer on the network: it is off, asleep or offline.
	ErrUnreachable = errors.New("tv is not reachable")
	// ErrWrongPIN means the TV did not accept the pairing code.
	ErrWrongPIN = errors.New("the TV did not accept the code")
	// ErrScreenshotNotPermitted means the TV turned the screenshot down because this client has no permission for it.
	ErrScreenshotNotPermitted = errors.New("the TV does not allow this client to take screenshots")
	// ErrScreenshotUnsupported means the TV's firmware has no screenshot call.
	ErrScreenshotUnsupported = errors.New("the TV has no screenshot call")
	// ErrScreenshotRefused means the TV could not or would not take the picture.
	ErrScreenshotRefused = errors.New("the TV refused to take a screenshot")
	// ErrPairingEnded means the pairing with a code is over on the TV: it was closed, timed out or refused.
	ErrPairingEnded = errors.New("the pairing on the TV has ended")
)

// Input is a TV source: InputTV or an HDMI port such as HDMI(2).
type Input string

// InputTV is the built-in tuner (live TV).
const InputTV Input = "tv"

const maxHDMI = 4

// HDMI returns the input for HDMI port n, counting from 1.
func HDMI(n int) Input { return Input("hdmi" + strconv.Itoa(n)) }

// ParseInput accepts "tv" or "hdmi1".."hdmi4", case-insensitive, with optional
// spaces, dashes or underscores ("HDMI 2", "hdmi-2").
func ParseInput(s string) (Input, error) {
	in := Input(strings.ToLower(strings.NewReplacer(" ", "", "-", "", "_", "").Replace(s)))
	if in == InputTV {
		return in, nil
	}
	if _, ok := in.HDMIPort(); ok {
		return in, nil
	}
	return "", fmt.Errorf("unknown input %q: want tv or hdmi1..hdmi%d", s, maxHDMI)
}

// HDMIPort returns the port number of an HDMI input; ok is false for any other input.
func (in Input) HDMIPort() (port int, ok bool) {
	rest, found := strings.CutPrefix(string(in), "hdmi")
	if !found {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 || n > maxHDMI || HDMI(n) != in {
		return 0, false
	}
	return n, true
}
