package tool

import (
	"context"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestViewImage(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "shot.png"))
	if err != nil {
		t.Fatal(err)
	}
	png.Encode(f, image.NewRGBA(image.Rect(0, 0, 10, 10)))
	f.Close()
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello"), 0o600)
	view := ViewImage(dir)

	out, err := view.Run(context.Background(), json.RawMessage(`{"path":"shot.png"}`))
	pic, ok := out.(Picture)
	if err != nil || !ok || len(pic.Images) != 1 || pic.Images[0].MediaType != "image/png" || !strings.HasPrefix(pic.Note, "Attached shot.png (image/png") {
		t.Errorf("view = %+v, %v", out, err)
	}
	if !strings.HasSuffix(view.Signature, "): Promise<string>") { // scripts get the note
		t.Errorf("signature = %q", view.Signature)
	}
	if _, err := view.Run(context.Background(), json.RawMessage(`{"path":"notes.txt"}`)); err == nil || !strings.Contains(err.Error(), "not an image") {
		t.Errorf("text file: err = %v", err)
	}
}
