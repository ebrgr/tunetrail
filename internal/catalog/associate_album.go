package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
)

type AssociateAlbumOpts struct {
	Artists           []*models.Artist
	ReleaseMbzID      uuid.UUID
	ReleaseGroupMbzID uuid.UUID
	ReleaseName       string
	TrackName         string // required
	Mbzc              mbz.MusicBrainzCaller
	SkipCacheImage    bool
	LocalOnly         bool // See SubmitListenOpts.localOnly.
}

// AssociateAlbum matches the release and creates an unknown one. With LocalOnly it neither asks an
// external source nor writes, and reports errNeedsLookup instead (#102).
func AssociateAlbum(ctx context.Context, d db.AlbumStore, opts AssociateAlbumOpts) (*models.Album, error) {
	l := logger.FromContext(ctx)
	if opts.TrackName == "" {
		return nil, errors.New("AssociateAlbum: required parameter TrackName missing")
	}
	releaseTitle := opts.ReleaseName
	if releaseTitle == "" {
		releaseTitle = opts.TrackName
	}
	if opts.ReleaseMbzID != uuid.Nil {
		l.Debug().Msgf("Associating album '%s' by MusicBrainz release ID", releaseTitle)
		return matchAlbumByMbzReleaseID(ctx, d, opts)
	} else {
		l.Debug().Msgf("Associating album '%s' by title and artist", releaseTitle)
		return matchAlbumByTitle(ctx, d, opts)
	}
}

// matchAlbumByMbzReleaseID never falls back to the title with LocalOnly: only MusicBrainz can tell
// another edition from an unconfirmed ID (#88, #102).
func matchAlbumByMbzReleaseID(ctx context.Context, d db.AlbumStore, opts AssociateAlbumOpts) (*models.Album, error) {
	l := logger.FromContext(ctx)
	a, err := d.GetAlbum(ctx, db.GetAlbumOpts{MusicBrainzID: opts.ReleaseMbzID})
	if err == nil {
		l.Debug().Msgf("Found release '%s' by MusicBrainz Release ID", a.Title)
		return &models.Album{
			ID:             a.ID,
			MbzID:          &opts.ReleaseMbzID,
			Title:          a.Title,
			VariousArtists: a.VariousArtists,
			Image:          a.Image,
		}, nil
	} else if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("matchAlbumByMbzReleaseID: %w", err)
	} else {
		l.Debug().Msgf("Album '%s' could not be found by MusicBrainz Release ID", opts.ReleaseName)
		if opts.LocalOnly {
			return nil, errNeedsLookup
		}
		// A failed identity check must reach now playing before it attempts any catalog writes.
		return createOrUpdateAlbumWithMbzReleaseID(ctx, d, opts)
	}
}

// createOrUpdateAlbumWithMbzReleaseID reports ErrCatalogChanged when another writer added the album
// during the external lookups (#102).
func createOrUpdateAlbumWithMbzReleaseID(ctx context.Context, d db.AlbumStore, opts AssociateAlbumOpts) (*models.Album, error) {
	l := logger.FromContext(ctx)

	if opts.Mbzc == nil {
		return matchAlbumByTitle(ctx, d, opts)
	}
	release, err := opts.Mbzc.GetRelease(ctx, opts.ReleaseMbzID)
	if err != nil || release == nil {
		l.Warn().Msg("createOrUpdateAlbumWithMbzReleaseID: MusicBrainz unreachable, falling back to release title matching")
		return matchAlbumByTitle(ctx, d, opts)
	}

	canonicalID, err := uuid.Parse(release.ID)
	if err != nil || canonicalID == uuid.Nil {
		return matchAlbumByTitle(ctx, d, opts)
	}
	if opts.ReleaseName != "" && release.Title != opts.ReleaseName {
		// As with listens, a different MusicBrainz title does not displace an existing match for the submitted name.
		album, err := findAlbumByTitles(ctx, d, opts.Artists, []string{opts.ReleaseName}, false)
		if !errors.Is(err, db.ErrNotFound) {
			return album, err
		}
	}
	if canonicalID != opts.ReleaseMbzID {
		// Reuse an existing redirect target even when the submitted title did not match.
		album, err := d.GetAlbum(ctx, db.GetAlbumOpts{MusicBrainzID: canonicalID})
		if !errors.Is(err, db.ErrNotFound) {
			return album, err
		}
	}
	opts.ReleaseMbzID = canonicalID

	titles := []string{release.Title, opts.ReleaseName}
	utils.Unique(&titles)

	// A confirmed release can reuse an unbound album or create a separate edition.
	album, err := findAlbumByTitles(ctx, d, opts.Artists, titles, true)
	if err == nil {
		l.Debug().Msgf("Found album %s, updating with MusicBrainz Release ID...", album.Title)
		err := d.UpdateAlbum(ctx, db.UpdateAlbumOpts{
			ID:            album.ID,
			MusicBrainzID: opts.ReleaseMbzID,
		})
		if err != nil {
			l.Err(err).Msg("createOrUpdateAlbumWithMbzReleaseID: failed to update album with MusicBrainz Release ID")
			return nil, fmt.Errorf("createOrUpdateAlbumWithMbzReleaseID: %w", err)
		}
		l.Debug().Msgf("Updated album '%s' with MusicBrainz Release ID", album.Title)

		if opts.ReleaseGroupMbzID != uuid.Nil {
			aliases, err := opts.Mbzc.GetReleaseTitles(ctx, opts.ReleaseGroupMbzID)
			if err == nil {
				l.Debug().Msgf("Associating aliases '%s' with Release '%s'", aliases, album.Title)
				err = d.SaveAlbumAliases(ctx, album.ID, aliases, "MusicBrainz")
				if err != nil {
					l.Err(err).Msg("createOrUpdateAlbumWithMbzReleaseID: failed to save aliases")
				}
			} else {
				l.Info().AnErr("err", err).Msg("createOrUpdateAlbumWithMbzReleaseID: failed to get release group from MusicBrainz")
			}
		}
	} else if !errors.Is(err, db.ErrNotFound) {
		l.Err(err).Msg("createOrUpdateAlbumWithMbzReleaseID: error while searching for album by MusicBrainz Release ID")
		return nil, fmt.Errorf("createOrUpdateAlbumWithMbzReleaseID: %w", err)
	} else {
		l.Debug().Msgf("Album %s could not be found. Creating...", release.Title)

		var variousArtists bool
		for _, artistCredit := range release.ArtistCredit {
			if artistCredit.Name == "Various Artists" {
				l.Debug().Msgf("MusicBrainz release group '%s' detected as being a Various Artists compilation release", release.Title)
				variousArtists = true
			}
		}

		l.Debug().Msg("Searching for album images...")
		var imgid uuid.UUID
		imgUrl, err := lookupAlbumImage(ctx, images.AlbumImageOpts{
			Artists:      utils.UniqueIgnoringCase(slices.Concat(utils.FlattenMbzArtistCreditNames(release.ArtistCredit), utils.FlattenArtistNames(opts.Artists))),
			Album:        release.Title,
			ReleaseMbzID: &opts.ReleaseMbzID,
		})

		if err == nil && imgUrl != "" {
			imgid = uuid.New()
		}

		if err != nil {
			l.Debug().Msgf("createOrUpdateAlbumWithMbzReleaseID: failed to get album images for %s: %s", release.Title, err.Error())
		}

		album, err = saveWithAutomaticImage(ctx, imgid, imgUrl, opts.SkipCacheImage, func() (*models.Album, error) {
			return d.SaveAlbum(ctx, db.SaveAlbumOpts{
				Title:          release.Title,
				MusicBrainzID:  opts.ReleaseMbzID,
				ArtistIDs:      utils.FlattenArtistIDs(opts.Artists),
				VariousArtists: variousArtists,
				Image:          imgid,
				ImageSrc:       imgUrl,
				OnlyIfAbsent:   &db.GetAlbumOpts{ArtistIDs: utils.FlattenArtistIDs(opts.Artists), Titles: titles, WithoutReleaseMBID: true},
			})
		})
		if err != nil {
			return nil, fmt.Errorf("createOrUpdateAlbumWithMbzReleaseID: %w", err)
		}

		if opts.ReleaseGroupMbzID != uuid.Nil {
			aliases, err := opts.Mbzc.GetReleaseTitles(ctx, opts.ReleaseGroupMbzID)
			if err == nil {
				l.Debug().Msgf("Associating aliases '%s' with Release '%s'", aliases, album.Title)
				err = d.SaveAlbumAliases(ctx, album.ID, aliases, "MusicBrainz")
				if err != nil {
					l.Err(err).Msg("createOrUpdateAlbumWithMbzReleaseID: failed to save aliases")
				}
			} else {
				l.Info().AnErr("err", err).Msg("createOrUpdateAlbumWithMbzReleaseID: failed to get release group from MusicBrainz")
			}
		}

		l.Debug().Msgf("Created album '%s' with MusicBrainz Release ID", album.Title)
	}

	return &models.Album{
		ID:             album.ID,
		MbzID:          &opts.ReleaseMbzID,
		Title:          album.Title,
		VariousArtists: album.VariousArtists,
	}, nil
}

// matchAlbumByTitle creates an unknown album, except with LocalOnly (#102).
func matchAlbumByTitle(ctx context.Context, d db.AlbumStore, opts AssociateAlbumOpts) (*models.Album, error) {
	l := logger.FromContext(ctx)

	var releaseName string
	if opts.ReleaseName != "" {
		releaseName = opts.ReleaseName
	} else {
		releaseName = opts.TrackName
	}

	// An unconfirmed release ID does not disqualify an existing name match.
	a, err := findAlbumByTitles(ctx, d, opts.Artists, []string{releaseName}, false)
	if err == nil {
		l.Debug().Msgf("Found album '%s' by artist and title", a.Title)
		if a.MbzID == nil && opts.ReleaseMbzID != uuid.Nil {
			l.Debug().Msgf("Updating album with id %d with MusicBrainz ID %s", a.ID, opts.ReleaseMbzID)
			err = d.UpdateAlbum(ctx, db.UpdateAlbumOpts{
				ID:            a.ID,
				MusicBrainzID: opts.ReleaseMbzID,
			})
			if err != nil {
				l.Err(err).Msg("matchAlbumByTitle: failed to associate existing release with MusicBrainz ID")
			}
		}
	} else if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("matchAlbumByTitle: %w", err)
	} else if opts.LocalOnly {
		return nil, errNeedsLookup
	} else {
		var imgid uuid.UUID
		imgUrl, err := lookupAlbumImage(ctx, images.AlbumImageOpts{
			Artists:      utils.FlattenArtistNames(opts.Artists),
			Album:        opts.ReleaseName,
			ReleaseMbzID: &opts.ReleaseMbzID,
		})
		if err == nil && imgUrl != "" {
			imgid = uuid.New()
		}
		if err != nil {
			l.Debug().AnErr("error", err).Msgf("matchAlbumByTitle: failed to get album images for %s", opts.ReleaseName)
		}

		a, err = saveWithAutomaticImage(ctx, imgid, imgUrl, opts.SkipCacheImage, func() (*models.Album, error) {
			return d.SaveAlbum(ctx, db.SaveAlbumOpts{
				Title:         releaseName,
				ArtistIDs:     utils.FlattenArtistIDs(opts.Artists),
				Image:         imgid,
				MusicBrainzID: opts.ReleaseMbzID,
				ImageSrc:      imgUrl,
				OnlyIfAbsent:  &db.GetAlbumOpts{ArtistIDs: utils.FlattenArtistIDs(opts.Artists), Titles: []string{releaseName}},
			})
		})
		if err != nil {
			return nil, fmt.Errorf("matchAlbumByTitle: %w", err)
		}
		l.Debug().Msgf("Created album '%s' with artist and title", a.Title)
	}

	return &models.Album{
		ID:    a.ID,
		Title: a.Title,
	}, nil
}

// findAlbumByTitles resolves aliases and credits with the appropriate release-ID filter.
func findAlbumByTitles(ctx context.Context, d db.AlbumStore, artists []*models.Artist, titles []string, unboundOnly bool) (*models.Album, error) {
	return d.GetAlbum(ctx, db.GetAlbumOpts{
		ArtistIDs: utils.FlattenArtistIDs(artists), Titles: titles, WithoutReleaseMBID: unboundOnly,
	})
}
