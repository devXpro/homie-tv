package lgwebos

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/devXpro/homie-tv/internal/shot"
	"github.com/devXpro/homie-tv/tv"
)

const (
	// captureURI is the capture call of the second-screen API: the TV writes a picture to path, serves it over HTTP
	// and answers with its imageUri. It is undocumented by LG; see docs/progress/SCREENSHOT.md for the sources.
	captureURI = "tv/executeOneShot"
	// capturePath is where the TV writes the picture (it is overwritten by the next screenshot).
	capturePath = "/tmp/homie-tv-screenshot.jpg"
	// webOS 4 turns a DISPLAY capture without a size down (CAPTURE_ERROR_03); 960x540 is the size the TV uses
	// by default.
	captureWidth, captureHeight = 960, 540
	// maxImageBytes bounds what is read from the TV's picture server.
	maxImageBytes = 10 << 20
)

// captureMethods are the ways to take a picture, in the order Screenshot tries them while the result is black:
// DISPLAY is the whole screen as shown (video plane, apps and menus), the others the video alone.
var captureMethods = []string{"DISPLAY", "SCREEN_WITH_SOURCE_VIDEO", "VIDEO", "SOURCE"}

var _ tv.Screenshotter = (*TV)(nil)

type capturePayload struct {
	Path   string `json:"path"`
	Method string `json:"method"`
	Format string `json:"format"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// Screenshot takes a picture of what the TV shows now. It asks for a DISPLAY capture and, while that comes back flat
// black, for the other methods in turn; the first picture with something in it is returned. When every method gives
// black, the first picture is returned with Black set: the TV withheld the picture (protected content, HDCP) or there
// is none. It changes nothing on the TV and needs a pairing.
//
// Errors: tv.ErrNotPaired, tv.ErrUnreachable, tv.ErrScreenshotNotPermitted (the TV answered 401),
// tv.ErrScreenshotUnsupported (no such call), tv.ErrScreenshotRefused (the TV said no), or another error when the
// picture could not be fetched or is not a picture.
func (t *TV) Screenshot(ctx context.Context) (tv.Screenshot, error) {
	if t.key == "" {
		return tv.Screenshot{}, fmt.Errorf("lgwebos: %w", tv.ErrNotPaired)
	}
	ctx, cancel := context.WithTimeout(ctx, t.shotTimeout)
	defer cancel()
	c, err := dial(ctx, t.addr)
	if err != nil {
		return tv.Screenshot{}, err
	}
	defer c.close()
	if _, err := c.register(ctx, t.key, false); err != nil {
		return tv.Screenshot{}, err
	}
	host, _, _ := net.SplitHostPort(t.addr) // New always joins a port

	var (
		best     *shot.Image
		bestFrom string
		firstErr error
		tried    []string
	)
methods:
	for _, method := range captureMethods {
		if ctx.Err() != nil {
			break
		}
		tried = append(tried, method)
		img, err := t.capture(ctx, c, host, method)
		switch {
		case errors.Is(err, tv.ErrScreenshotNotPermitted), errors.Is(err, tv.ErrScreenshotUnsupported):
			if best != nil {
				break methods
			}
			return tv.Screenshot{}, err
		case err != nil:
			if firstErr == nil {
				firstErr = err
			}
			continue
		case !img.Black:
			return screenshot(img, method, tried, false), nil
		case best == nil:
			best, bestFrom = &img, method
		}
	}
	if best == nil {
		if firstErr == nil {
			firstErr = fmt.Errorf("lgwebos: screenshot: %w", ctx.Err())
		}
		return tv.Screenshot{}, firstErr
	}
	return screenshot(*best, bestFrom, tried, true), nil
}

func screenshot(img shot.Image, method string, tried []string, black bool) tv.Screenshot {
	return tv.Screenshot{
		Data: img.Data, MIME: img.MIME, Width: img.Width, Height: img.Height, Method: method, Tried: tried, Black: black,
	}
}

// capture takes one picture by method on the registered connection c and fetches it from the TV at host.
func (t *TV) capture(ctx context.Context, c *conn, host, method string) (shot.Image, error) {
	p := capturePayload{Path: capturePath, Method: method, Format: "JPG", Width: captureWidth, Height: captureHeight}
	raw, err := c.request(ctx, captureURI, p)
	var re *requestError
	if errors.As(err, &re) && sizeRejected(re.text) {
		p.Width, p.Height = 0, 0 // the firmware may know only its own size
		raw, err = c.request(ctx, captureURI, p)
	}
	if err != nil {
		return shot.Image{}, classify(err)
	}
	var r struct {
		ImageURI string `json:"imageUri"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || r.ImageURI == "" {
		return shot.Image{}, fmt.Errorf("lgwebos: %w: the TV took the picture but did not say where it is: %s",
			tv.ErrScreenshotRefused, raw)
	}
	data, err := t.fetchImage(ctx, host, r.ImageURI)
	if err != nil {
		return shot.Image{}, err
	}
	img, err := shot.Prepare(data)
	if err != nil {
		return shot.Image{}, fmt.Errorf("lgwebos: %w", err)
	}
	return img, nil
}

// sizeRejected reports whether the TV turned the capture down because of its size.
func sizeRejected(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "capture_error_03") || strings.Contains(text, "out of range")
}

// classify words a failed capture request: 401 is a missing permission, 404 a firmware without the call; anything
// else the TV said is a refusal, with its words.
func classify(err error) error {
	var re *requestError
	if !errors.As(err, &re) {
		return err
	}
	text := strings.ToLower(re.text)
	switch {
	case strings.Contains(text, "401") || strings.Contains(text, "insufficient permissions"):
		return fmt.Errorf("%w (%w)", tv.ErrScreenshotNotPermitted, err)
	case strings.Contains(text, "404") || strings.Contains(text, "no such service"):
		return fmt.Errorf("%w (%w)", tv.ErrScreenshotUnsupported, err)
	}
	return fmt.Errorf("%w (%w)", tv.ErrScreenshotRefused, err)
}

// fetchImage downloads the picture the TV announced. Only the TV at host is asked, whatever host the imageUri names:
// a TV often advertises localhost or its own name, and an address from the TV's reply must never take the request
// elsewhere. The scheme and port are kept (webOS serves the picture on 3000 over HTTP or on 3001 over HTTPS, with a
// certificate of its own, which cannot be verified); when the TV does not answer there, the same path is tried on
// the other of the two. Redirects are not followed.
func (t *TV) fetchImage(ctx context.Context, host, imageURI string) ([]byte, error) {
	u, err := url.Parse(imageURI)
	if err != nil {
		return nil, fmt.Errorf("lgwebos: the TV sent a picture address that is not a URL: %w", err)
	}
	if u.Scheme == "" && u.Host == "" && strings.HasPrefix(u.Path, "/") {
		u.Scheme = "http"
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("lgwebos: the TV sent a picture address with the scheme %q, not http or https", u.Scheme)
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "3000", "https": "3001"}[scheme]
	}
	urls := []url.URL{{Scheme: scheme, Host: net.JoinHostPort(host, port), Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}}
	switch {
	case scheme == "http" && port == "3000":
		alt := urls[0]
		alt.Scheme, alt.Host = "https", net.JoinHostPort(host, "3001")
		urls = append(urls, alt)
	case scheme == "https" && port == "3001":
		alt := urls[0]
		alt.Scheme, alt.Host = "http", net.JoinHostPort(host, "3000")
		urls = append(urls, alt)
	}
	var first error
	for _, u := range urls {
		data, err := t.get(ctx, u.String())
		if err == nil {
			return data, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

// get reads one picture from the TV, at most maxImageBytes of it.
func (t *TV) get(ctx context.Context, addr string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, t.commandTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("lgwebos: %w", err)
	}
	resp, err := t.imageHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lgwebos: fetch the picture from the TV: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lgwebos: the TV's picture server answered HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("lgwebos: read the picture from the TV: %w", err)
	case len(data) > maxImageBytes:
		return nil, fmt.Errorf("lgwebos: the TV's picture is bigger than %d MB", maxImageBytes>>20)
	}
	return data, nil
}

// newImageClient is the client for the TV's picture server. It follows no redirect, uses no proxy (the TV is on the
// LAN) and accepts the TV's self-signed certificate: the TV has no other kind, and the request goes to its address
// only, which fetchImage fixes.
func newImageClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the TV's certificate is self-signed
		},
	}
}
