package webui

import (
	"context"
	"fmt"
	"strings"

	"github.com/ebrgr/tunetrail/internal/coveraccent"
)

// playingAccent returns the cover's three colours as "L C H,L C H,L C H" (OKLCH) for
// the "Now playing" block, or "" when the cover has no viable colour (grey art, no art,
// unreadable cache). cover-accent.js adjusts them to the theme chosen in the browser.
// The colours are read from the image cache of the server (#158).
func (h *Pages) playingAccent(ctx context.Context, cover string) string {
	p, ok := h.options.ImageCache.CoverAccentURL(ctx, cover)
	if !ok {
		return ""
	}
	return accentColors(p)
}

func accentColors(p coveraccent.Palette) string {
	parts := make([]string, len(p))
	for i, c := range p {
		// Shortest exact form, so the browser solves from the same numbers as Go.
		parts[i] = fmt.Sprintf("%v %v %v", c.L, c.C, c.H)
	}
	return strings.Join(parts, ",")
}
