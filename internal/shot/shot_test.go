package shot

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"testing"
)

// scene is a picture with some structure: gradients and stripes, so that it neither compresses to nothing nor is flat.
//
//nolint:gosec // test pictures: the values are made to fit a byte
func scene(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 255 / w), G: uint8(y * 255 / h), B: uint8((x/16 + y/16) % 2 * 200), A: 255})
		}
	}
	return img
}

// noisy is scene with a little grain, which a PNG cannot squeeze.
//
//nolint:gosec // test pictures: a fixed seed makes the grain the same every run, and the values fit a byte
func noisy(w, h int) *image.RGBA {
	img := scene(w, h)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] ^= uint8(rng.IntN(8))
		img.Pix[i+1] ^= uint8(rng.IntN(8))
		img.Pix[i+2] ^= uint8(rng.IntN(8))
	}
	return img
}

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func encodeJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPrepareSmallPassesThrough(t *testing.T) {
	tests := []struct {
		name, mime string
		data       []byte
	}{
		{"jpeg", "image/jpeg", encodeJPEG(t, scene(640, 360))},
		{"png", "image/png", encodePNG(t, solid(320, 180, color.RGBA{R: 200, G: 30, B: 30, A: 255}))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Prepare(tt.data)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Data, tt.data) || got.MIME != tt.mime || got.Black {
				t.Errorf("got %s black=%v changed=%v, want the same %s picture untouched", got.MIME, got.Black,
					!bytes.Equal(got.Data, tt.data), tt.mime)
			}
		})
	}
}

func TestPrepareBigPNGBecomesASmallJPEG(t *testing.T) {
	data := encodePNG(t, noisy(1920, 1080))
	if len(data) <= MaxBytes {
		t.Fatalf("test picture is only %d bytes", len(data))
	}
	got, err := Prepare(data)
	if err != nil {
		t.Fatal(err)
	}
	if got.MIME != "image/jpeg" || got.Width != 960 || got.Height != 540 || len(got.Data) > MaxBytes {
		t.Errorf("got %s %dx%d %d bytes, want a JPEG of 960x540 within %d bytes", got.MIME, got.Width, got.Height,
			len(got.Data), MaxBytes)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(got.Data))
	if err != nil || cfg.Width != got.Width || cfg.Height != got.Height {
		t.Errorf("the data is not a JPEG of %dx%d: %v %+v", got.Width, got.Height, err, cfg)
	}
}

func TestPrepareWideJPEGIsShrunk(t *testing.T) {
	got, err := Prepare(encodeJPEG(t, scene(2560, 1440)))
	if err != nil {
		t.Fatal(err)
	}
	if got.Width != 1280 || got.Height != 720 || len(got.Data) > MaxBytes {
		t.Errorf("got %dx%d %d bytes, want 1280x720 within %d bytes", got.Width, got.Height, len(got.Data), MaxBytes)
	}
}

func TestBlack(t *testing.T) {
	edge := solid(960, 540, color.RGBA{A: 255}) // bright border, black middle: what a streaming app shows
	for y := range 540 {
		for x := range 960 {
			if x < 100 || x >= 860 || y < 60 || y >= 480 {
				edge.SetRGBA(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}
	tests := []struct {
		name  string
		img   image.Image
		black bool
	}{
		{"all black", solid(960, 540, color.RGBA{A: 255}), true},
		{"near black", solid(960, 540, color.RGBA{R: 4, G: 4, B: 4, A: 255}), true},
		{"black middle, bright edge", edge, true},
		{"grey", solid(960, 540, color.RGBA{R: 90, G: 90, B: 90, A: 255}), false},
		{"scene", scene(960, 540), false},
		{"tiny", solid(2, 2, color.RGBA{A: 255}), false},
	}
	for _, tt := range tests {
		if got := IsBlack(tt.img); got != tt.black {
			t.Errorf("%s: IsBlack = %v, want %v", tt.name, got, tt.black)
		}
	}
	got, err := Prepare(encodeJPEG(t, solid(960, 540, color.RGBA{A: 255})))
	if err != nil || !got.Black {
		t.Errorf("Prepare of a black JPEG: black=%v err=%v", got.Black, err)
	}
}

func TestPrepareRejects(t *testing.T) {
	var g bytes.Buffer
	if err := gif.Encode(&g, scene(16, 16), nil); err != nil {
		t.Fatal(err)
	}
	truncated := encodePNG(t, scene(64, 64))
	truncated = truncated[:len(truncated)/2]
	tests := map[string][]byte{
		"empty":     nil,
		"text":      []byte("<html>403</html>"),
		"gif":       g.Bytes(),
		"truncated": truncated,
	}
	for name, data := range tests {
		if _, err := Prepare(data); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
