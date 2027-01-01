package imagecache

import (
	"context"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/google/uuid"
)

// HeaderAccent reads color metadata; older caches are backfilled through bounded decoding.
// A missing cover is decorative and uses the same safe neutral fallback as invalid metadata.
func (c *Cache) HeaderAccent(ctx context.Context, imageURL string) string {
	const fallback = "#253044"
	id, ok := artworkID(imageURL)
	if !ok {
		return fallback
	}
	file := c.colorPath(id)
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		// Share legacy extraction with derivative work; canceled visitors can stop waiting.
		err = c.resize.Do(ctx, id.String()+"/color", func(workCtx context.Context) error {
			if _, e := os.Stat(file); e == nil {
				return nil
			}
			source, e := os.Open(c.BuildImagePath(id, ImageSizeSource))
			if e != nil {
				return e
			}
			defer source.Close()
			return imagepipeline.WithDecoded(workCtx, source, func(img image.Image) error {
				return c.saveColor(workCtx, id, imagepipeline.AverageColor(img))
			})
		})
		if err == nil {
			data, err = os.ReadFile(file)
		}
	}
	if err != nil {
		return fallback
	}
	return contrastColor(string(data), fallback)
}

// artworkID extracts the image UUID from the two served URL shapes:
// /image/<uuid>/<file> (legacy) and /image/profile/<profile>/<uuid>/<file> (ISSUE-161).
// Any other shape is rejected so arbitrary strings never reach the filesystem.
func artworkID(imageURL string) (uuid.UUID, bool) {
	parts := strings.Split(imageURL, "/")
	var raw string
	switch {
	case len(parts) == 4 && parts[1] == "image":
		raw = parts[2]
	case len(parts) == 6 && parts[1] == "image" && parts[2] == "profile":
		raw = parts[4]
	default:
		return uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	return id, err == nil && id != uuid.Nil
}

// contrastColor darkens the average until white text has at least 7:1 contrast.
// The gradient only adds black, so every point retains that minimum in every theme.
func contrastColor(value, fallback string) string {
	if len(value) != 7 || value[0] != '#' {
		return fallback
	}
	var r, g, b uint8
	if n, err := fmt.Sscanf(value, "#%02x%02x%02x", &r, &g, &b); err != nil || n != 3 {
		return fallback
	}
	linear := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= .04045 {
			return s / 12.92
		}
		return math.Pow((s+.055)/1.055, 2.4)
	}
	for .2126*linear(r)+.7152*linear(g)+.0722*linear(b) > .1 {
		r = uint8(float64(r) * .95)
		g = uint8(float64(g) * .95)
		b = uint8(float64(b) * .95)
	}
	return fmt.Sprintf("#%02x%02x%02x", r, g, b)
}

// colorPath keeps metadata inside the image directory so orphan collection removes both.
func (c *Cache) colorPath(id uuid.UUID) string {
	return filepath.Join(filepath.Dir(c.BuildImagePath(id, ImageSizeSource)), "average-color")
}

// saveColor atomically publishes metadata without exposing partial color strings.
func (c *Cache) saveColor(ctx context.Context, id uuid.UUID, color string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(c.colorPath(id)), ".color-*")
	if err != nil {
		return fmt.Errorf("create artwork color: %w", err)
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err = io.WriteString(file, color); err != nil {
		return fmt.Errorf("write artwork color: %w", err)
	}
	if err = file.Close(); err != nil {
		return fmt.Errorf("close artwork color: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), c.colorPath(id)); err != nil {
		return fmt.Errorf("publish artwork color: %w", err)
	}
	return nil
}
