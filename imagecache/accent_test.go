package imagecache

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func savePlain366(t *testing.T, c *Cache, fill color.NRGBA) uuid.UUID {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			img.SetNRGBA(x, y, fill)
		}
	}
	var input bytes.Buffer
	require.NoError(t, png.Encode(&input, img))
	id := uuid.New()
	require.NoError(t, c.SaveImageContext(context.Background(), id, &input))
	return id
}

// TestCoverAccent366 checks the backfill, the stored "none" result, recovery from a damaged
// file and removal together with the image.
func TestCoverAccent366(t *testing.T) {
	c := cache033(t)
	ctx := context.Background()
	orange := savePlain366(t, c, color.NRGBA{230, 120, 40, 255})
	p, ok := c.CoverAccent(ctx, orange)
	require.True(t, ok)
	require.InDelta(t, 50, p[0].H, 15)
	require.FileExists(t, c.accentPath(orange))
	// A stored palette is read without the image files.
	require.NoError(t, os.Remove(c.BuildImagePath(orange, ImageSizeSource)))
	_, ok = c.CoverAccentURL(ctx, "/image/"+orange.String()+"/640x640.webp")
	require.True(t, ok)
	// Damaged metadata yields no accent and is removed.
	require.NoError(t, os.WriteFile(c.accentPath(orange), []byte("evil"), 0600))
	_, ok = c.CoverAccent(ctx, orange)
	require.False(t, ok)
	require.NoFileExists(t, c.accentPath(orange))

	grey := savePlain366(t, c, color.NRGBA{128, 128, 128, 255})
	_, ok = c.CoverAccent(ctx, grey)
	require.False(t, ok)
	raw, err := os.ReadFile(c.accentPath(grey))
	require.NoError(t, err)
	require.Equal(t, "none", string(raw))
	require.NoError(t, c.DeleteImage(grey))
	require.NoFileExists(t, c.accentPath(grey))

	_, ok = c.CoverAccent(ctx, uuid.New())
	require.False(t, ok)
	_, ok = c.CoverAccentURL(ctx, "/web-assets/fallback.svg")
	require.False(t, ok)
}
