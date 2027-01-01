package imagecache

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestArtworkColor073 checks publication, legacy recovery, missing art and corrupt metadata.
func TestArtworkColor073(t *testing.T) {
	c := cache033(t)
	ctx := context.Background()
	id := uuid.New()
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := range 4 {
		for x := range 4 {
			img.SetNRGBA(x, y, color.NRGBA{255, 180, 60, 255})
		}
	}
	var input bytes.Buffer
	require.NoError(t, png.Encode(&input, img))
	require.NoError(t, c.SaveImageContext(ctx, id, &input))
	raw, err := os.ReadFile(c.colorPath(id))
	require.NoError(t, err)
	require.Equal(t, "#ffb43c", string(raw))
	url := "/image/" + id.String() + "/640x640.webp"
	accent := c.HeaderAccent(ctx, url)
	require.NotEqual(t, "#253044", accent)
	// Reading valid metadata must not decode the source again.
	source, err := os.ReadFile(c.BuildImagePath(id, ImageSizeSource))
	require.NoError(t, err)
	require.NoError(t, os.Remove(c.BuildImagePath(id, ImageSizeSource)))
	require.Equal(t, accent, c.HeaderAccent(ctx, url))
	require.NoError(t, os.WriteFile(c.BuildImagePath(id, ImageSizeSource), source, 0600))
	require.NoError(t, os.Remove(c.colorPath(id)))
	require.NotEqual(t, "#253044", c.HeaderAccent(ctx, url))
	require.FileExists(t, c.colorPath(id))
	require.NoError(t, os.WriteFile(c.colorPath(id), []byte("red; background:url(evil)"), 0600))
	require.Equal(t, "#253044", c.HeaderAccent(ctx, url))
	for _, url := range []string{"", "/web-assets/fallback.svg", "/image/nope/640x640.webp", "/image/" + uuid.NewString() + "/640x640.webp"} {
		require.Equal(t, "#253044", c.HeaderAccent(ctx, url))
	}
	require.NoError(t, c.DeleteImage(id))
	require.NoFileExists(t, c.colorPath(id))
}

// TestHeaderAccentProfileURL checks the profile-scoped URL served today (ISSUE-179) against the legacy shape.
func TestHeaderAccentProfileURL(t *testing.T) {
	c := cache033(t)
	ctx := context.Background()
	id := uuid.New()
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := range 4 {
		for x := range 4 {
			img.SetNRGBA(x, y, color.NRGBA{200, 40, 40, 255})
		}
	}
	var input bytes.Buffer
	require.NoError(t, png.Encode(&input, img))
	require.NoError(t, c.SaveImageContext(ctx, id, &input))
	legacy := c.HeaderAccent(ctx, "/image/"+id.String()+"/640x640.webp")
	require.NotEqual(t, "#253044", legacy)
	require.Equal(t, legacy, c.HeaderAccent(ctx, "/image/profile/1/"+id.String()+"/640x640.webp"))
	for _, url := range []string{
		"/image/profile/1/nope/640x640.webp",
		"/image/profile/1/" + uuid.Nil.String() + "/640x640.webp",
		"/image/other/1/" + id.String() + "/640x640.webp",
		"/image/profile/1/" + id.String() + "/x/640x640.webp",
	} {
		require.Equal(t, "#253044", c.HeaderAccent(ctx, url), url)
	}
	require.NoError(t, c.DeleteImage(id))
}

// TestHeaderContrast073 independently verifies WCAG contrast over the full RGB cube sampled by 17.
func TestHeaderContrast073(t *testing.T) {
	luminance := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= .04045 {
			return s / 12.92
		}
		return math.Pow((s+.055)/1.055, 2.4)
	}
	for r := 0; r <= 255; r += 17 {
		for g := 0; g <= 255; g += 17 {
			for b := 0; b <= 255; b += 17 {
				original := fmt.Sprintf("#%02x%02x%02x", r, g, b)
				result := contrastColor(original, "#253044")
				var red, green, blue uint8
				n, err := fmt.Sscanf(result, "#%02x%02x%02x", &red, &green, &blue)
				require.NoError(t, err)
				require.Equal(t, 3, n)
				ratio := 1.05 / (.2126*luminance(red) + .7152*luminance(green) + .0722*luminance(blue) + .05)
				require.GreaterOrEqual(t, ratio, 7.0, original)
			}
		}
	}
}
