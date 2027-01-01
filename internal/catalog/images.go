package catalog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
)

// Finds any images in all image_cache folders and deletes them if they are not associated with
// an album or artist. The first failed association check is returned with its image ID instead of
// logged here, so the caller reports a failure once (#86). cache is the folder it collects (#158).
func PruneOrphanedImages(ctx context.Context, store db.ImageStore, cache *imagecache.Cache) error {
	// A canceled collection must not remain blocked behind publication.
	unlockPublication, err := cache.LockPublicationContext(ctx)
	if err != nil {
		return fmt.Errorf("acquire image collection gate: %w", err)
	}
	defer unlockPublication()
	l := logger.FromContext(ctx)
	var collectionErr error
	count := 0
	memo := make(map[uuid.UUID]bool)

	iterationErr := cache.ForEachCachedImageID(func(imageID uuid.UUID) {
		// Reserved IDs can be published before their database association commits.
		if cache.PublicationReservedLocked(imageID) {
			return
		}
		var err error
		exists, seen := memo[imageID]
		if !seen {
			exists, err = store.ImageHasAssociation(ctx, imageID)
			if err != nil {
				if collectionErr == nil {
					collectionErr = fmt.Errorf("check association of image %s: %w", imageID, err)
				}
				return
			}
			memo[imageID] = exists
		}

		if !exists {
			err := cache.DeleteImage(imageID)
			if err != nil {
				l.Err(err).Msgf("PruneOrphanedImages: Failed to delete image with ID %s", imageID.String())
			}
			l.Debug().Msgf("PruneOrphanedImages: Purged image with ID '%s'", imageID.String())
			count++
		}
	})

	l.Info().Msgf("PruneOrphanedImages: Purged %d images", count)
	return errors.Join(iterationErr, collectionErr)
}

// startupBackfillLimit bounds how many items of each kind one startup looks up. Without a record
// of failed attempts, an unbounded pass repeats every failure on every start (ISSUE-307).
const startupBackfillLimit = 100

// logBackfillCut records that a startup backfill stopped at the limit with items still pending.
func logBackfillCut(ctx context.Context, task string) {
	logger.FromContext(ctx).Info().
		Int("limit", startupBackfillLimit).
		Msgf("%s: Stopped at the startup limit; remaining items wait for the next start or, for images, for their page to be opened", task)
}

// FetchMissingArtistImages backfills missing images using the startup registry.
func FetchMissingArtistImages(ctx context.Context, store db.ArtistStore, sources *images.Registry) error {
	l := logger.FromContext(ctx)
	l.Info().Msg("FetchMissingArtistImages: Starting backfill of missing artist images")

	start, err := store.RandomArtistWithoutImage(ctx)
	if err != nil {
		return fmt.Errorf("FetchMissingArtistImages: failed to choose where to start: %w", err)
	}
	attempted, cut, err := startupBackfill(ctx, start,
		func(from int32) ([]*models.Artist, error) {
			l.Debug().Int32("ID", from).Msg("Fetching artist images to backfill from ID")
			return store.ArtistsWithoutImages(ctx, from)
		},
		func(artist *models.Artist) int32 { return artist.ID },
		func(artist *models.Artist) { fetchArtistImage(ctx, store, sources, artist, nil) },
	)
	switch {
	case err != nil:
		return fmt.Errorf("FetchMissingArtistImages: failed to fetch artists for image backfill: %w", err)
	case cut:
		logBackfillCut(ctx, "FetchMissingArtistImages")
	case attempted == 0:
		l.Info().Msg("FetchMissingArtistImages: No artists with missing images found")
	default:
		l.Info().Msg("FetchMissingArtistImages: Finished fetching missing artist images")
	}
	return nil
}

// artistImageOpts supplies the catalog MBID and the names available for fallback.
func artistImageOpts(ctx context.Context, store db.ArtistStore, artist *models.Artist) images.ArtistImageOpts {
	var aliases []string
	if aliasrow, err := store.GetAllArtistAliases(ctx, artist.ID); err == nil {
		aliases = utils.FlattenAliases(aliasrow)
	}
	if len(aliases) == 0 {
		aliases = []string{artist.Name}
	}
	return images.ArtistImageOpts{Aliases: aliases, MBID: artist.MbzID}
}

// albumImageOpts is the album counterpart of artistImageOpts.
func albumImageOpts(album *models.Album) images.AlbumImageOpts {
	return images.AlbumImageOpts{
		Artists:      utils.FlattenSimpleArtistNames(album.Artists),
		Album:        album.Title,
		ReleaseMbzID: album.MbzID,
	}
}

// fetchArtistImage looks one artist photo up and stores it. It reports whether the providers
// returned one; hold, when set, discards a result that must not be saved anymore. Above debug the logs carry
// the catalog ID, never the name (#153).
func fetchArtistImage(ctx context.Context, store db.ArtistStore, sources *images.Registry, artist *models.Artist, hold func() bool) bool {
	l := logger.FromContext(ctx)
	l.Debug().
		Str("title", artist.Name).
		Msg("FetchMissingArtistImages: Attempting to fetch missing artist image")

	imgUrl, imgErr := sources.GetArtistImage(ctx, artistImageOpts(ctx, store, artist))
	// A lookup ended by a shutdown is not a failure to report; one out of time is (#86).
	if errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	if imgErr != nil || imgUrl == "" {
		l.Err(imgErr).
			Int32("artist_id", artist.ID).
			Msg("FetchMissingArtistImages: Failed to fetch artist image")
		return false
	}
	if hold != nil && hold() {
		return false
	}
	saved, err := store.SetArtistImageIfMissing(ctx, artist.ID, uuid.New(), imgUrl)
	if err != nil {
		l.Err(err).
			Int32("artist_id", artist.ID).
			Msg("FetchMissingArtistImages: Failed to update artist with image in database")
		return false
	}
	if saved {
		l.Info().
			Int32("artist_id", artist.ID).
			Msg("FetchMissingArtistImages: Successfully fetched missing artist image")
	}
	return true
}

// FetchMissingAlbumImages backfills missing images using the startup registry.
func FetchMissingAlbumImages(ctx context.Context, store db.AlbumStore, sources *images.Registry) error {
	l := logger.FromContext(ctx)
	l.Info().Msg("FetchMissingAlbumImages: Starting backfill of missing album images")

	start, err := store.RandomAlbumWithoutImage(ctx)
	if err != nil {
		return fmt.Errorf("FetchMissingAlbumImages: failed to choose where to start: %w", err)
	}
	attempted, cut, err := startupBackfill(ctx, start,
		func(from int32) ([]*models.Album, error) {
			l.Debug().Int32("ID", from).Msg("Fetching album images to backfill from ID")
			return store.AlbumsWithoutImages(ctx, from)
		},
		func(album *models.Album) int32 { return album.ID },
		func(album *models.Album) { fetchAlbumImage(ctx, store, sources, album, nil) },
	)
	switch {
	case err != nil:
		return fmt.Errorf("FetchMissingAlbumImages: failed to fetch albums for image backfill: %w", err)
	case cut:
		logBackfillCut(ctx, "FetchMissingAlbumImages")
	case attempted == 0:
		l.Info().Msg("FetchMissingAlbumImages: No albums with missing images found")
	default:
		l.Info().Msg("FetchMissingAlbumImages: Finished fetching missing album images")
	}
	return nil
}

// fetchAlbumImage is the album counterpart of fetchArtistImage.
func fetchAlbumImage(ctx context.Context, store db.AlbumStore, sources *images.Registry, album *models.Album, hold func() bool) bool {
	l := logger.FromContext(ctx)
	l.Debug().
		Str("title", album.Title).
		Msg("FetchMissingAlbumImages: Attempting to fetch missing album image")

	imgUrl, imgErr := sources.GetAlbumImage(ctx, albumImageOpts(album))
	// A lookup ended by a shutdown is not a failure to report; one out of time is (#86).
	if errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	if imgErr != nil || imgUrl == "" {
		l.Err(imgErr).
			Int32("album_id", album.ID).
			Msg("FetchMissingAlbumImages: Failed to fetch album image")
		return false
	}
	if hold != nil && hold() {
		return false
	}
	saved, err := store.SetAlbumImageIfMissing(ctx, album.ID, uuid.New(), imgUrl)
	if err != nil {
		l.Err(err).
			Int32("album_id", album.ID).
			Msg("FetchMissingAlbumImages: Failed to update album with image in database")
		return false
	}
	if saved {
		l.Info().
			Int32("album_id", album.ID).
			Msg("FetchMissingAlbumImages: Successfully fetched missing album image")
	}
	return true
}

// MigrateImageCache moves the covers of the former folder layout into cache (#158).
func MigrateImageCache(ctx context.Context, store db.ImageStore, cache *imagecache.Cache) error {
	l := logger.FromContext(ctx)
	cacheDir := path.Join(cfg.ConfigDir(), imagecache.ImageCacheDir)

	legacyLargeDir := path.Join(cacheDir, "large")
	if _, err := os.Stat(legacyLargeDir); os.IsNotExist(err) {
		return nil // nothing to migrate
	}

	uploadedImages, err := store.GetUserUploadedImageIDs(ctx)
	if err != nil {
		return fmt.Errorf("MigrateImageCache: failed to fetch uploaded image IDs: %w", err)
	}

	l.Debug().Msgf("MigrateImageCache: %d user uploaded images must be migrated", len(uploadedImages))
	l.Debug().Any("UUIDs", uploadedImages).Msg("Image IDs to be migrated")

	count := 0

	migrated := make(map[uuid.UUID]bool, len(uploadedImages))
	for _, id := range uploadedImages {
		migrated[id] = false
	}

	dirs := []string{"full", "large", "medium", "small"}

	for _, dir := range dirs {
		dirPath := path.Join(cacheDir, dir)
		entries, err := os.ReadDir(dirPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("MigrateImageCache: failed to read directory %s: %w", dirPath, err)
		}

		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}

			filename := entry.Name()
			filePath := path.Join(dirPath, entry.Name())

			if filename == "default_img" {
				if err := os.Remove(filePath); err != nil {
					l.Err(err).Msgf("MigrateImageCache: failed to remove default_img file %s", filePath)
				}
				continue
			}

			imageid, err := uuid.Parse(filename)
			if err != nil {
				l.Err(err).Msgf("MigrateImageCache: found non-uuid filename '%s', this must be removed manually", filePath)
			}

			alreadyMigrated, isUploaded := migrated[imageid]
			if isUploaded && !alreadyMigrated {
				destPath := cache.BuildImagePath(imageid, imagecache.ImageSizeSource)
				// The new folder is private, like the ones of new covers (#91).
				if err := os.MkdirAll(filepath.Dir(destPath), 0700); err != nil {
					l.Err(err).Msgf("MigrateImageCache: failed to create destination dir for %s", destPath)
				} else if err := os.Rename(filePath, destPath); err != nil {
					l.Err(err).Msgf("MigrateImageCache: failed to migrate image %s to %s", filePath, destPath)
				} else {
					migrated[imageid] = true
					count++
				}
			} else {
				if err := os.Remove(filePath); err != nil {
					l.Err(err).Msgf("MigrateImageCache: failed to remove file %s", filePath)
				}
			}
		}
	}

	for _, dir := range dirs {
		dirPath := path.Join(cacheDir, dir)
		if err := os.Remove(dirPath); err != nil && !os.IsNotExist(err) {
			l.Err(err).Msgf("MigrateImageCache: failed to remove directory %s, it must be removed manually", dirPath)
		}
	}

	l.Info().Msgf("MigrateImageCache: %d user uploaded images were migrated", count)

	return nil
}
