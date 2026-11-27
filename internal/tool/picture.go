package tool

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/spiiritual/steel/internal/llm"
	"github.com/spiiritual/steel/internal/picture"
)

// Picture is a tool result the model sees as images. A script gets Note,
// a string; Images go to the model with the script's result, so code
// can't hide them or read their bytes.
type Picture struct {
	Note   string
	Images []llm.Image
}

// MarshalText makes a Picture a string in scripts and in its signature.
func (p Picture) MarshalText() ([]byte, error) { return []byte(p.Note), nil }

// ViewImage returns image.view, which shows the model an image file.
// Relative paths are in dir.
func ViewImage(dir string) Tool {
	type args struct {
		Path string `json:"path" desc:"The image file, e.g. a screenshot you saved"`
	}
	return New("image.view",
		fmt.Sprintf("Look at an image file (PNG, JPEG, GIF or WebP): you see the image itself with this script's result, scaled to at most %d px on its long side. Relative paths are in %s. To see a screen or page, save a screenshot to a file first, then view it.", picture.MaxEdge, dir),
		func(ctx context.Context, a args) (Picture, error) {
			path := a.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			im, err := picture.Load(path)
			if err != nil {
				return Picture{}, err
			}
			return Picture{
				Note:   fmt.Sprintf("Attached %s (%s, %d KB); you'll see it with this script's result.", a.Path, im.MediaType, (len(im.Data)+1023)/1024),
				Images: []llm.Image{im},
			}, nil
		})
}
