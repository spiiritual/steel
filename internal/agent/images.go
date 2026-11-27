package agent

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/spiiritual/steel/internal/llm"
)

// Images stay in history until /new, but a request can only carry so many:
// Anthropic takes 100 images and 32 MB per request. Over a limit, the
// oldest images are left out of what's sent, never out of history. They're
// left out in steps rather than one per new image: what's left out is part
// of the cached prefix, so each change to it costs the whole prompt cache.
const (
	maxImages      = 100
	imageCountStep = 20
	// Base64 bytes, as sent. The rest of the 32 MB is for text.
	maxImageBytes = 24 << 20
	imageByteStep = 10 << 20
)

// leftOutNote replaces images left out of a request.
const leftOutNote = "[%d image(s) left out to keep the request within the API's limits. Don't describe them beyond what you already said about them; if you need one again, look at it again or ask the user to send it again.]"

// rejectedNote replaces images the model's API refused.
const rejectedNote = "[%d image(s) removed: the model's API couldn't take them (%s). Don't try to look at them again.]"

// boundImages returns msgs with its oldest images replaced by a note if
// there are more than a request may carry. msgs itself is unchanged.
//
// The cut depends only on msgs, so it stays put between steps without
// saving anything: by count, it moves every imageCountStep images; by
// size, every imageByteStep bytes. Each message's images go together.
func boundImages(msgs []llm.Message) []llm.Message {
	var sizes []int // per image, oldest first
	var owner []int // the message each image is in
	total := 0
	for i, m := range msgs {
		for _, im := range m.Images {
			n := base64.StdEncoding.EncodedLen(len(im.Data))
			sizes, owner = append(sizes, n), append(owner, i)
			total += n
		}
	}
	drop := 0
	if over := len(sizes) - maxImages; over > 0 {
		drop = roundUp(over, imageCountStep)
	}
	if over := total - maxImageBytes; over > 0 {
		need, k := roundUp(over, imageByteStep), 0
		for freed := 0; freed < need && k < len(sizes); k++ {
			freed += sizes[k]
		}
		drop = max(drop, k)
	}
	if drop == 0 {
		return msgs
	}
	last := owner[min(drop, len(owner))-1] // the newest message losing images
	out := slices.Clone(msgs)
	for i := range out[:last+1] {
		out[i] = withoutImages(out[i], leftOutNote)
	}
	return out
}

func roundUp(n, step int) int { return (n + step - 1) / step * step }

// withoutImages returns m with its images replaced by note, formatted with
// their count and args.
func withoutImages(m llm.Message, note string, args ...any) llm.Message {
	if len(m.Images) == 0 {
		return m
	}
	text := fmt.Sprintf(note, append([]any{len(m.Images)}, args...)...)
	m.Content = strings.TrimSpace(m.Content + "\n" + text)
	m.Images = nil
	return m
}

// dropRejectedImages removes the newest images from history after the
// model's API refused a request over an image: the newest is the likely
// cause, since the request before it went through. No request with it ever
// succeeded, so nothing cached is lost. It reports false if there were none
// to remove, or /new started a new generation.
func (s *Session) dropRejectedImages(gen int, cause error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.gen {
		return false
	}
	for i := len(s.history) - 1; i >= 0; i-- {
		if len(s.history[i].Images) > 0 {
			s.history[i] = withoutImages(s.history[i], rejectedNote, firstLine(cause.Error(), 200))
			return true
		}
	}
	return false
}

// firstLine is s's first line, cut to at most n bytes.
func firstLine(s string, n int) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "…"
	}
	return s
}
