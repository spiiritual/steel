// Package picture turns image files into llm.Images a model can take:
// a type the providers accept, at most MaxEdge pixels on the long side
// and at most MaxBytes.
package picture

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"

	"github.com/spiiritual/steel/internal/llm"
)

const (
	// MaxEdge is the longest side sent. Anthropic scales anything larger
	// down to about this anyway, so more only costs upload and storage.
	MaxEdge = 1568
	// MaxBytes is the most an image may take once prepared; Anthropic
	// refuses images over 5 MB.
	MaxBytes = 4 << 20
	// maxInput bounds what's read, and maxPixels what's decoded, so a
	// huge or hostile file can't exhaust memory.
	maxInput  = 50 << 20
	maxPixels = 60_000_000
)

// ErrNotImage means the data isn't an image type the model can see.
var ErrNotImage = errors.New("not an image the model can see: PNG, JPEG, GIF and WebP are")

// Load reads and prepares the image file at path.
func Load(path string) (llm.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return llm.Image{}, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > maxInput {
		return llm.Image{}, fmt.Errorf("%s is %d MB; images up to %d MB can be viewed", path, st.Size()>>20, maxInput>>20)
	}
	var b bytes.Buffer
	if _, err := b.ReadFrom(f); err != nil {
		return llm.Image{}, err
	}
	return Prepare(b.Bytes())
}

// Prepare checks data's type and scales it down to MaxEdge if needed.
// PNG stays PNG (sharp text in screenshots) unless that's too big; JPEG
// stays JPEG; a GIF becomes a PNG of its first frame. WebP, which the
// standard library can't decode, passes through unchanged if small enough.
func Prepare(data []byte) (llm.Image, error) {
	if len(data) > maxInput {
		return llm.Image{}, fmt.Errorf("image is %d MB; up to %d MB can be viewed", len(data)>>20, maxInput>>20)
	}
	kind := http.DetectContentType(data)
	switch kind {
	case "image/webp":
		if len(data) > MaxBytes {
			return llm.Image{}, fmt.Errorf("WebP image is %d MB; WebP is sent as is, so it must be under %d MB", len(data)>>20, MaxBytes>>20)
		}
		return llm.Image{MediaType: kind, Data: data}, nil
	case "image/png", "image/jpeg", "image/gif":
	default:
		return llm.Image{}, ErrNotImage
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return llm.Image{}, fmt.Errorf("unreadable image: %w", err)
	}
	if cfg.Width*cfg.Height > maxPixels {
		return llm.Image{}, fmt.Errorf("image is %dx%d; images up to %d megapixels can be viewed", cfg.Width, cfg.Height, maxPixels/1_000_000)
	}
	if kind != "image/gif" && max(cfg.Width, cfg.Height) <= MaxEdge && len(data) <= MaxBytes {
		return llm.Image{MediaType: kind, Data: data}, nil // already fine: send the original bytes
	}

	var img image.Image
	switch kind {
	case "image/png":
		img, err = png.Decode(bytes.NewReader(data))
	case "image/jpeg":
		img, err = jpeg.Decode(bytes.NewReader(data))
	case "image/gif":
		img, err = gif.Decode(bytes.NewReader(data))
	}
	if err != nil {
		return llm.Image{}, fmt.Errorf("unreadable image: %w", err)
	}
	img = shrink(img, MaxEdge)

	var out bytes.Buffer
	if kind != "image/jpeg" {
		if err := png.Encode(&out, img); err != nil {
			return llm.Image{}, err
		}
		if out.Len() <= MaxBytes {
			return llm.Image{MediaType: "image/png", Data: out.Bytes()}, nil
		}
		out.Reset()
	}
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 85}); err != nil {
		return llm.Image{}, err
	}
	if out.Len() > MaxBytes {
		return llm.Image{}, fmt.Errorf("image is still %d MB after scaling down", out.Len()>>20)
	}
	return llm.Image{MediaType: "image/jpeg", Data: out.Bytes()}, nil
}

// shrink scales img down so neither side exceeds edge, averaging each
// output pixel's box of source pixels. Smaller images are returned as is.
func shrink(img image.Image, edge int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if max(w, h) <= edge {
		return img
	}
	nw, nh := edge, max(1, h*edge/w)
	if h > w {
		nw, nh = max(1, w*edge/h), edge
	}
	src := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(src, src.Bounds(), img, b.Min, draw.Src)
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := range nh {
		y0, y1 := y*h/nh, max((y+1)*h/nh, y*h/nh+1)
		for x := range nw {
			x0, x1 := x*w/nw, max((x+1)*w/nw, x*w/nw+1)
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				row := src.Pix[sy*src.Stride:]
				for sx := x0; sx < x1; sx++ {
					p := row[sx*4 : sx*4+4]
					r, g, bl, a = r+uint64(p[0]), g+uint64(p[1]), bl+uint64(p[2]), a+uint64(p[3])
					n++
				}
			}
			d := dst.Pix[y*dst.Stride+x*4:]
			d[0], d[1], d[2], d[3] = uint8(r/n), uint8(g/n), uint8(bl/n), uint8(a/n)
		}
	}
	return dst
}
