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

func savePlain366(t *testing.T, c color.NRGBA) uuid.UUID {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			img.SetNRGBA(x, y, c)
		}
	}
	var input bytes.Buffer
	require.NoError(t, png.Encode(&input, img))
	id := uuid.New()
	require.NoError(t, SaveImageContext(context.Background(), id, &input))
	return id
}

// TestCoverAccent366 checks the backfill, the stored "none" result, recovery from a damaged
// file and removal together with the image.
func TestCoverAccent366(t *testing.T) {
	cache033(t)
	ctx := context.Background()
	orange := savePlain366(t, color.NRGBA{230, 120, 40, 255})
	p, ok := CoverAccent(ctx, orange)
	require.True(t, ok)
	require.InDelta(t, 50, p[0].H, 15)
	require.FileExists(t, accentPath(orange))
	// A stored palette is read without the image files.
	require.NoError(t, os.Remove(BuildImagePath(orange, ImageSizeSource)))
	_, ok = CoverAccentURL(ctx, "/image/"+orange.String()+"/640x640.webp")
	require.True(t, ok)
	// Damaged metadata yields no accent and is removed.
	require.NoError(t, os.WriteFile(accentPath(orange), []byte("evil"), 0600))
	_, ok = CoverAccent(ctx, orange)
	require.False(t, ok)
	require.NoFileExists(t, accentPath(orange))

	grey := savePlain366(t, color.NRGBA{128, 128, 128, 255})
	_, ok = CoverAccent(ctx, grey)
	require.False(t, ok)
	raw, err := os.ReadFile(accentPath(grey))
	require.NoError(t, err)
	require.Equal(t, "none", string(raw))
	require.NoError(t, DeleteImage(grey))
	require.NoFileExists(t, accentPath(grey))

	_, ok = CoverAccent(ctx, uuid.New())
	require.False(t, ok)
	_, ok = CoverAccentURL(ctx, "/web-assets/fallback.svg")
	require.False(t, ok)
}
