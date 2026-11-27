package picture

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func encoded(t *testing.T, w, h int, enc func(*bytes.Buffer, image.Image) error) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	var b bytes.Buffer
	if err := enc(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pngOf(b *bytes.Buffer, img image.Image) error  { return png.Encode(b, img) }
func jpegOf(b *bytes.Buffer, img image.Image) error { return jpeg.Encode(b, img, nil) }
func gifOf(b *bytes.Buffer, img image.Image) error  { return gif.Encode(b, img, nil) }

func size(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Width, cfg.Height
}

// A screenshot that already fits is sent byte for byte.
func TestSmallImageIsUnchanged(t *testing.T) {
	data := encoded(t, 1280, 800, pngOf)
	im, err := Prepare(data)
	if err != nil {
		t.Fatal(err)
	}
	if im.MediaType != "image/png" || !bytes.Equal(im.Data, data) {
		t.Errorf("got %s, %d bytes; want the original PNG", im.MediaType, len(im.Data))
	}
}

// A large photo is scaled to MaxEdge on its long side, keeping its shape
// and its type.
func TestLargeImageIsScaledDown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		enc      func(*bytes.Buffer, image.Image) error
		w, h     int
		wantType string
		wantW    int
		wantH    int
	}{
		{"landscape jpeg", jpegOf, 4000, 3000, "image/jpeg", MaxEdge, 1176},
		{"portrait png", pngOf, 2000, 4000, "image/png", 784, MaxEdge},
		{"gif becomes png", gifOf, 300, 200, "image/png", 300, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			im, err := Prepare(encoded(t, tc.w, tc.h, tc.enc))
			if err != nil {
				t.Fatal(err)
			}
			if w, h := size(t, im.Data); im.MediaType != tc.wantType || w != tc.wantW || h != tc.wantH {
				t.Errorf("got %s %dx%d, want %s %dx%d", im.MediaType, w, h, tc.wantType, tc.wantW, tc.wantH)
			}
		})
	}
}

func TestNotAnImage(t *testing.T) {
	if _, err := Prepare([]byte("%PDF-1.7 not a picture")); !errors.Is(err, ErrNotImage) {
		t.Errorf("err = %v, want ErrNotImage", err)
	}
}
