package imagecache

import (
	"context"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"

	"github.com/ebrgr/tunetrail/internal/coveraccent"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/google/uuid"
)

// accentPath sits next to average-color, so orphan collection removes it with the image (ISSUE-366).
func (c *Cache) accentPath(id uuid.UUID) string {
	return filepath.Join(filepath.Dir(c.BuildImagePath(id, ImageSizeSource)), "accent")
}

// CoverAccent returns the cover palette of an image ID. The first read decodes a cached
// variant once (bounded by the shared image work group) and stores the result, including
// "no viable colour", so later reads only open a small file. Any failure means no accent:
// the caller keeps the theme colours.
func (c *Cache) CoverAccent(ctx context.Context, id uuid.UUID) (coveraccent.Palette, bool) {
	if id == uuid.Nil {
		return coveraccent.Palette{}, false
	}
	file := c.accentPath(id)
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		err = c.resize.Do(ctx, id.String()+"/accent", func(workCtx context.Context) error {
			if _, e := os.Stat(file); e == nil {
				return nil
			}
			// The medium variant is plenty for a 40x40 sample and much cheaper than the source.
			source, e := os.Open(c.BuildImagePath(id, ImageSizeMedium))
			if e != nil {
				if source, e = os.Open(c.BuildImagePath(id, ImageSizeSource)); e != nil {
					return e
				}
			}
			defer source.Close()
			return imagepipeline.WithDecoded(workCtx, source, func(img image.Image) error {
				return c.saveAccent(workCtx, id, coveraccent.Encode(coveraccent.Extract(img)))
			})
		})
		if err == nil {
			data, err = os.ReadFile(file)
		}
	}
	if err != nil {
		return coveraccent.Palette{}, false
	}
	p, ok, err := coveraccent.Decode(string(data))
	if err != nil {
		// A damaged file is removed so the next read recomputes it.
		_ = os.Remove(file)
		return coveraccent.Palette{}, false
	}
	return p, ok
}

// CoverAccentURL resolves a served image URL (see artworkID) to its cover palette.
func (c *Cache) CoverAccentURL(ctx context.Context, imageURL string) (coveraccent.Palette, bool) {
	id, ok := artworkID(imageURL)
	if !ok {
		return coveraccent.Palette{}, false
	}
	return c.CoverAccent(ctx, id)
}

// saveAccent publishes the palette atomically, like saveColor.
func (c *Cache) saveAccent(ctx context.Context, id uuid.UUID, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(c.accentPath(id)), ".accent-*")
	if err != nil {
		return fmt.Errorf("create cover accent: %w", err)
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err = io.WriteString(file, value); err != nil {
		return fmt.Errorf("write cover accent: %w", err)
	}
	if err = file.Close(); err != nil {
		return fmt.Errorf("close cover accent: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), c.accentPath(id)); err != nil {
		return fmt.Errorf("publish cover accent: %w", err)
	}
	return nil
}
