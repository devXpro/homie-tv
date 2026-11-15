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

var (
	// ErrNotPaired means the TV does not know this client: it was never paired or forgot the pairing.
	ErrNotPaired = errors.New("tv is not paired")
	// ErrUnreachable means the TV did not answer on the network: it is off, asleep or offline.
	ErrUnreachable = errors.New("tv is not reachable")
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
