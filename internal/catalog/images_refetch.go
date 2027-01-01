package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
)

// RefetchOutcome tells the administrator what one on-request lookup did (ISSUE-308).
type RefetchOutcome string

const (
	// RefetchSaved stored a cover for the item.
	RefetchSaved RefetchOutcome = "saved"
	// RefetchUnchanged found the address the current cover already came from.
	RefetchUnchanged RefetchOutcome = "unchanged"
	// RefetchNotFound covers "no such image" and unavailable or disabled providers alike,
	// because the provider lookup does not tell them apart.
	RefetchNotFound RefetchOutcome = "not_found"
	// RefetchDownloadFailed found an address whose file could not be stored.
	RefetchDownloadFailed RefetchOutcome = "download_failed"
	// RefetchProtected is an upload or a cover of unknown origin, which is never replaced.
	RefetchProtected RefetchOutcome = "protected"
	// RefetchBusy means the cover changed, or was being published, while the lookup ran.
	RefetchBusy RefetchOutcome = "busy"
)

// RefetchStore is what one on-request lookup reads and writes.
type RefetchStore interface {
	db.ArtistStore
	db.AlbumStore
	db.ImageRefetchStore
}

// ReplaceableCover reports whether a lookup may replace the stored cover: there is none, or it
// came from a web address. Uploads and unknown origins are kept.
func ReplaceableCover(record db.ImageRecord) bool {
	if record.Image == "" {
		return true
	}
	source := strings.ToLower(record.Source)
	return strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://")
}

// RefetchImage looks the image of one artist or album up again. The current cover stays until
// the new file is downloaded, and it is swapped only if nothing else changed it meanwhile. No
// file is deleted here; the startup collector removes what loses its association. hold, when
// set, discards a result that must not be saved anymore. The new file goes to cache (#158).
func RefetchImage(ctx context.Context, store RefetchStore, sources *images.Registry, cache *imagecache.Cache, kind string, id int32, hold func() bool) (RefetchOutcome, error) {
	record, err := store.ImageRecord(ctx, kind, id)
	if err != nil {
		return "", fmt.Errorf("RefetchImage: %w", err)
	}
	if !ReplaceableCover(record) {
		return RefetchProtected, nil
	}
	// A cover that lost its file first tries its own address, so the same image comes back even when
	// no provider answers (#18). The stored address keeps its public-network restriction.
	lost := coverFileMissing(cache, record)
	if lost {
		outcome, err := storeFetchedImage(ctx, store, cache, kind, id, record, record.Source, hold)
		if err != nil || outcome != RefetchDownloadFailed {
			return outcome, err
		}
	}
	source, err := lookupItemImage(ctx, store, sources, kind, id)
	if err != nil {
		return "", fmt.Errorf("RefetchImage: %w", err)
	}
	// Providers swallow their errors, so an expired deadline is checked on its own.
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("RefetchImage: %w", err)
	}
	if source == "" {
		return RefetchNotFound, nil
	}
	if lost && source == record.Source {
		// This address has just failed.
		return RefetchDownloadFailed, nil
	}
	if sameCover(cache, record, source) {
		return RefetchUnchanged, nil
	}
	return storeFetchedImage(ctx, store, cache, kind, id, record, source, hold)
}

// storeFetchedImage downloads source under a new ID and swaps it in while the item still holds the
// cover in record. When the address of record itself is dead, that is remembered for the list.
func storeFetchedImage(ctx context.Context, store RefetchStore, cache *imagecache.Cache, kind string, id int32, record db.ImageRecord, source string, hold func() bool) (RefetchOutcome, error) {
	image := uuid.New()
	release, err := cache.ReservePublication(ctx, image)
	if err != nil {
		return "", fmt.Errorf("RefetchImage: reserve: %w", err)
	}
	defer release()
	if err := cache.DownloadImageContext(ctx, image, source); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("RefetchImage: %w", ctx.Err())
		}
		if old, parseErr := uuid.Parse(record.Image); parseErr == nil && source == record.Source && errors.Is(err, imagefetch.ErrGone) {
			cache.MarkAddressGone(ctx, old)
		}
		logger.FromContext(ctx).Warn().Err(err).Msg("RefetchImage: Failed to download the image; the current cover is kept")
		return RefetchDownloadFailed, nil
	}

	// Deferred after release, so the gate is free again when the reservation is dropped.
	unlock, err := cache.LockPublicationContext(ctx)
	if err != nil {
		return "", fmt.Errorf("RefetchImage: %w", err)
	}
	defer unlock()
	// A cover another publication still holds is left alone.
	if old, parseErr := uuid.Parse(record.Image); parseErr == nil && cache.PublicationReservedLocked(old) {
		return RefetchBusy, nil
	}
	if hold != nil && hold() {
		return RefetchBusy, nil
	}
	saved, err := store.ReplaceFetchedImage(ctx, kind, id, record.Image, image, source)
	if err != nil {
		return "", fmt.Errorf("RefetchImage: %w", err)
	}
	if !saved {
		return RefetchBusy, nil
	}
	return RefetchSaved, nil
}

// lookupItemImage asks the providers for one item. A provider error counts as "not found".
func lookupItemImage(ctx context.Context, store RefetchStore, sources *images.Registry, kind string, id int32) (string, error) {
	var source string
	var lookupErr error
	switch kind {
	case "artist":
		artist, err := store.GetArtist(ctx, db.GetArtistOpts{ID: id})
		if err != nil {
			return "", err
		}
		source, lookupErr = sources.GetArtistImage(ctx, artistImageOpts(ctx, store, artist))
	case "album":
		album, err := store.GetAlbum(ctx, db.GetAlbumOpts{ID: id})
		if err != nil {
			return "", err
		}
		source, lookupErr = sources.GetAlbumImage(ctx, albumImageOpts(album))
	default:
		return "", db.ErrInvalidInput
	}
	if lookupErr != nil {
		logger.FromContext(ctx).Debug().Err(lookupErr).Msg("RefetchImage: No image from the providers")
		return "", nil
	}
	return source, nil
}

// sameCover reports that the found address is the current cover's and its file is still cached.
// A missing file is downloaded again under a new ID.
func sameCover(cache *imagecache.Cache, record db.ImageRecord, source string) bool {
	image, err := uuid.Parse(record.Image)
	if err != nil || strings.TrimSuffix(record.Source, "#"+imagefetch.PublicSourceFragment) != source {
		return false
	}
	return cache.RecordedFileState(image) == imagecache.FilePresent
}

// coverFileMissing reports that the item records a cover whose file is not on this server.
func coverFileMissing(cache *imagecache.Cache, record db.ImageRecord) bool {
	image, err := uuid.Parse(record.Image)
	return err == nil && cache.RecordedFileState(image) != imagecache.FilePresent
}
