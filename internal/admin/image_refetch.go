package admin

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/models"
)

// refetchTimeout keeps one request below the usual reverse proxy limit of a minute.
const refetchTimeout = 30 * time.Second

// ArtworkRefetchStore authorizes and serves one on-request image lookup.
type ArtworkRefetchStore interface {
	MediaStore
	catalog.RefetchStore
}

// RefetchArtwork looks the image of one artist or album of the shared catalog up again
// (ISSUE-308). It uses the startup providers and shares image admission with uploads.
// The new file is saved in cache (#158).
func RefetchArtwork(ctx context.Context, s ArtworkRefetchStore, sources *images.Registry, cache *imagecache.Cache, user *models.User, kind string, id int32, hold func() bool) (catalog.RefetchOutcome, error) {
	if err := AuthorizeService(ctx, s, user, ManageCatalog, nil); err != nil {
		return "", err
	}
	if id <= 0 || kind != "artist" && kind != "album" {
		return "", db.ErrInvalidInput
	}
	ctx, cancel := context.WithTimeout(ctx, refetchTimeout)
	defer cancel()
	ctx, release, err := AcquireImageAdmission(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return catalog.RefetchImage(db.WithoutProfile(ctx), s, sources, cache, kind, id, hold)
}
