// Package shot turns the picture a TV hands over into what goes to the assistant: it checks that the bytes are a
// JPEG or PNG, tells a black frame from a picture, and keeps big pictures small. Standard library only.
package shot

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // registers the PNG decoder
)

const (
	// MaxWidth is the widest picture that goes on unchanged; a wider one is shrunk to it or below.
	MaxWidth = 1280
	// MaxBytes is the size above which a picture is encoded again as a smaller JPEG.
	MaxBytes = 300 << 10
	// maxPixels bounds what is decoded: a decompression bomb inside a small file must not eat the memory.
	maxPixels = 40 << 20
	// A frame is black when the middle of it is this dark and this flat (the thresholds home-assistant-lg-tv uses).
	blackMean, blackVariance = 12.0, 4.0
	// samples is the grid of pixels per side that the black check looks at.
	samples = 48
)

// Image is a picture ready for the assistant.
type Image struct {
	Data   []byte
	MIME   string // image/jpeg or image/png
	Width  int
	Height int
	// Black is true when the middle of the frame is flat black: the TV withheld the picture, or there is none.
	Black bool
}

// Prepare checks data and returns it as an Image. A JPEG or PNG within MaxWidth and MaxBytes goes through
// unchanged; anything bigger is shrunk (a whole number of pixels per pixel, no resampling libraries) and encoded
// as a JPEG of the best quality that fits in MaxBytes.
func Prepare(data []byte) (Image, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("the TV sent something that is not a JPEG or PNG picture: %w", err)
	}
	if format != "jpeg" && format != "png" {
		return Image{}, fmt.Errorf("the TV sent a %s picture, not a JPEG or PNG", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return Image{}, fmt.Errorf("the TV sent a picture of %dx%d pixels", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("the TV sent a broken picture: %w", err)
	}
	out := Image{Data: data, MIME: "image/" + format, Width: cfg.Width, Height: cfg.Height, Black: IsBlack(img)}
	if cfg.Width <= MaxWidth && len(data) <= MaxBytes {
		return out, nil
	}
	img = shrink(img, (cfg.Width+MaxWidth-1)/MaxWidth)
	out.Width, out.Height, out.MIME = img.Bounds().Dx(), img.Bounds().Dy(), "image/jpeg"
	for _, q := range []int{80, 70, 60, 50, 40} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
			return Image{}, fmt.Errorf("encode the picture: %w", err)
		}
		out.Data = buf.Bytes()
		if len(out.Data) <= MaxBytes {
			break
		}
	}
	return out, nil
}

// IsBlack reports whether the middle half of img is flat black. A streaming app keeps its picture in the middle and
// its menus around the edge, so a black middle with a bright edge is a picture the TV withheld all the same.
func IsBlack(img image.Image) bool {
	b := img.Bounds()
	if b.Dx() < 4 || b.Dy() < 4 {
		return false
	}
	x0, y0 := b.Min.X+b.Dx()/4, b.Min.Y+b.Dy()/4
	w, h := b.Dx()/2, b.Dy()/2
	var sum, sumSq float64
	for j := range samples {
		for i := range samples {
			y := luma(img.At(x0+i*w/samples, y0+j*h/samples))
			sum += y
			sumSq += y * y
		}
	}
	n := float64(samples * samples)
	mean := sum / n
	return mean < blackMean && sumSq/n-mean*mean < blackVariance
}

// luma is the brightness of c, 0 to 255.
func luma(c color.Color) float64 {
	r, g, b, _ := c.RGBA()
	return (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) / 257
}

// shrink returns img with every factor x factor block of pixels averaged into one.
func shrink(img image.Image, factor int) image.Image {
	if factor <= 1 {
		return img
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, max(b.Dx()/factor, 1), max(b.Dy()/factor, 1)))
	for y := range out.Rect.Dy() {
		for x := range out.Rect.Dx() {
			var r, g, bl, n uint32
			for dy := range factor {
				for dx := range factor {
					px, py := b.Min.X+x*factor+dx, b.Min.Y+y*factor+dy
					if px >= b.Max.X || py >= b.Max.Y {
						continue
					}
					cr, cg, cb, _ := img.At(px, py).RGBA()
					r, g, bl, n = r+cr, g+cg, bl+cb, n+1
				}
			}
			if n > 0 {
				// Each channel is a 16-bit sum over n pixels, so the average shifted down by 8 bits fits a byte.
				out.SetRGBA(x, y, color.RGBA{R: uint8(r / n >> 8), G: uint8(g / n >> 8), B: uint8(bl / n >> 8), A: 255}) //nolint:gosec // see above
			}
		}
	}
	return out
}
