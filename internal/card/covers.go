package card

import (
	"context"
	"errors"
	"image"
	"os"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/google/uuid"
)

// busyRetry is the wait between attempts while the shared image pipeline is full.
const busyRetry = 100 * time.Millisecond

// CachedCover reads a cover from the local image cache only: it derives the size from
// the stored source when needed and never downloads. A missing or unreadable file
// yields nil (the placeholder). A busy image pipeline (imports, downloads) is retried
// until the card deadline and then fails the card, so that a temporary condition
// never changes what the image shows. cache is the image cache of the server (#158).
func CachedCover(ctx context.Context, cache *imagecache.Cache, id uuid.UUID, size int) (image.Image, error) {
	for {
		cover, err := readCover(ctx, cache, id, size)
		if !errors.Is(err, imagepipeline.ErrBusy) {
			return cover, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(err, ctx.Err())
		case <-time.After(busyRetry):
		}
	}
}

func readCover(ctx context.Context, cache *imagecache.Cache, id uuid.UUID, size int) (image.Image, error) {
	variant := imagecache.ImageSizeLarge
	if size <= imagecache.ImageSizeMedium.Width() {
		variant = imagecache.ImageSizeMedium
	}
	var cover image.Image
	info, err := cache.GetImageContext(ctx, id, variant.String()+".webp")
	if err == nil {
		var file *os.File
		if file, err = os.Open(info.Path); err == nil {
			defer file.Close()
			err = imagepipeline.WithDecoded(ctx, file, func(img image.Image) error { cover = img; return nil })
		}
	}
	if err != nil {
		if errors.Is(err, imagepipeline.ErrBusy) || ctx.Err() != nil {
			return nil, errors.Join(err, ctx.Err())
		}
		return nil, nil
	}
	return cover, nil
}
