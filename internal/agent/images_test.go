package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/spiiritual/steel/internal/llm"
)

// photos returns n user messages with one image of size raw bytes each.
func photos(n, size int) []llm.Message {
	var msgs []llm.Message
	for i := range n {
		msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: fmt.Sprint(i), Images: []llm.Image{{MediaType: "image/png", Data: make([]byte, size)}}})
	}
	return msgs
}

// leftOut counts the leading messages whose images were left out, checking
// that every one after them kept its images.
func leftOut(t *testing.T, msgs []llm.Message) int {
	t.Helper()
	n := 0
	for n < len(msgs) && len(msgs[n].Images) == 0 {
		if !strings.Contains(msgs[n].Content, "left out") {
			t.Fatalf("message %d lost its image without a note: %q", n, msgs[n].Content)
		}
		n++
	}
	for _, m := range msgs[n:] {
		if len(m.Images) == 0 {
			t.Fatalf("an image after the cut was left out: %q", m.Content)
		}
	}
	return n
}

// Over the count limit, the oldest images are left out in steps, so the
// cut, and the cached prefix with it, stays put while new images arrive.
func TestImageCountCapMovesInSteps(t *testing.T) {
	for _, tc := range []struct{ images, want int }{
		{100, 0}, {101, 20}, {110, 20}, {120, 20}, {121, 40},
	} {
		msgs := photos(tc.images, 10)
		got := leftOut(t, boundImages(msgs))
		if got != tc.want {
			t.Errorf("%d images: %d left out, want %d", tc.images, got, tc.want)
		}
		if len(msgs[0].Images) != 1 {
			t.Fatal("history itself was changed")
		}
	}
}

// Over the size limit too, in steps of imageByteStep.
func TestImageSizeCapMovesInSteps(t *testing.T) {
	const size = 3 << 20 // 4 MB in base64
	for _, tc := range []struct{ images, want int }{
		{6, 0}, // 24 MB
		{7, 3}, // 28 MB: 10 MB must go, so 3 images
		{8, 3}, // 32 MB: still the same 10 MB step
		{9, 5}, // 36 MB: 20 MB must go
	} {
		if got := leftOut(t, boundImages(photos(tc.images, size))); got != tc.want {
			t.Errorf("%d images of 4 MB: %d left out, want %d", tc.images, got, tc.want)
		}
	}
}

// An image the API refuses is removed from history for good, with a note
// saying why, and the turn goes on without it.
func TestRejectedImageIsRemoved(t *testing.T) {
	h := newHarness(t, Config{}, func(i int, _ context.Context, req llm.Request) (llm.Message, error) {
		if llm.HasImages(req.Messages) {
			return llm.Message{}, fmt.Errorf("%w: 400 Bad Request: Could not process image", llm.ErrImageRejected)
		}
		return text("what image?"), nil
	})
	h.ss.Send("c", "look", Image{MediaType: "image/png", Data: []byte("bad")})
	if d := h.waitTurn(); d.Err != nil {
		t.Fatal(d.Err)
	}
	h.ss.Send("c", "hm")
	h.waitTurn()
	msgs := h.llm.req(2).Messages // the next turn: the image stays gone
	if m := msgs[0]; len(m.Images) != 0 || !strings.HasPrefix(m.Content, "look\n[1 image(s) removed: the model's API couldn't take them (the model's API rejected an image: 400 Bad Request: Could not process image)") {
		t.Errorf("first message = %q, %d images", m.Content, len(m.Images))
	}
	if got := roles(msgs[1:]); got != "assistant:what image? user:hm" {
		t.Errorf("rest = %s", got)
	}
}
