package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

type AssociateArtistsOpts struct {
	ArtistMbzIDs  []uuid.UUID
	ArtistNames   []string
	ArtistMbidMap []ArtistMbidMap
	ArtistName    string
	TrackTitle    string
	Mbzc          mbz.MusicBrainzCaller

	SkipCacheImage bool
	LocalOnly      bool // See SubmitListenOpts.localOnly.
}

// AssociateArtists matches the credited artists and creates the unknown ones. With LocalOnly it
// neither asks an external source nor writes, and reports errNeedsLookup instead (#102).
func AssociateArtists(ctx context.Context, d db.ArtistStore, opts AssociateArtistsOpts) ([]*models.Artist, error) {
	l := logger.FromContext(ctx)

	var result []*models.Artist

	// use mbid map first, as it is the most reliable way to get mbid for artists
	if len(opts.ArtistMbidMap) > 0 {
		l.Debug().Msg("Associating artists by MusicBrainz ID(s) mappings")
		mbzMatches, err := matchArtistsByMBIDMappings(ctx, d, opts)
		if err != nil {
			return nil, fmt.Errorf("AssociateArtists: %w", err)
		}
		result = append(result, mbzMatches...)
	}

	if len(opts.ArtistMbzIDs) > len(result) {
		l.Debug().Msg("Associating artists by list of MusicBrainz ID(s)")
		mbzMatches, err := matchArtistsByMBID(ctx, d, opts, result)
		if err != nil {
			return nil, fmt.Errorf("AssociateArtists: %w", err)
		}
		result = append(result, mbzMatches...)
	}

	if len(opts.ArtistNames) > len(result) {
		l.Debug().Msg("Associating artists by list of artist names")
		nameMatches, err := matchArtistsByNames(ctx, opts.ArtistNames, result, d, opts)
		if err != nil {
			return nil, fmt.Errorf("AssociateArtists: %w", err)
		}
		result = append(result, nameMatches...)
	}

	// Resolve plain text only after trying supplied identifiers and names.
	if len(result) < 1 {
		names, err := parseAssociationArtistNames(ctx, d, opts)
		if err != nil {
			return nil, err
		}
		allArtists := slices.Concat(opts.ArtistNames, names)
		l.Debug().Msgf("Associating artists by artist name(s) %v and track title '%s'", allArtists, opts.TrackTitle)
		fallbackMatches, err := matchArtistsByNames(ctx, allArtists, nil, d, opts)
		if err != nil {
			return nil, fmt.Errorf("AssociateArtists: %w", err)
		}
		result = append(result, fallbackMatches...)
	}

	return result, nil
}

// parseAssociationArtistNames uses the same text fallback for both name and MBID association.
func parseAssociationArtistNames(ctx context.Context, d db.ArtistStore, opts AssociateArtistsOpts) ([]string, error) {
	names, err := parseArtistsWithCatalog(opts.ArtistName, opts.TrackTitle, cfg.ArtistSeparators(), func(names []string) (map[string]bool, error) {
		return d.KnownFeaturedArtists(ctx, names)
	})
	if err != nil {
		return nil, fmt.Errorf("associate featured artists: %w", err)
	}
	return names, nil
}

// matchArtistsByMBIDMappings leaves the ID of an artist found by name unsaved with LocalOnly (#102).
func matchArtistsByMBIDMappings(ctx context.Context, d db.ArtistStore, opts AssociateArtistsOpts) ([]*models.Artist, error) {
	l := logger.FromContext(ctx)
	var result []*models.Artist

	for _, a := range opts.ArtistMbidMap {
		artist, err := d.GetArtist(ctx, db.GetArtistOpts{
			MusicBrainzID: a.Mbid,
		})
		if err == nil {
			l.Debug().Msgf("Artist '%s' found by MusicBrainz ID", artist.Name)
			result = append(result, artist)
			continue
		}
		if !errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("matchArtistsByMBIDMappings: %w", err)
		}

		artist, err = d.GetArtist(ctx, db.GetArtistOpts{
			Name: a.Artist,
		})
		if err == nil {
			l.Debug().Msgf("Artist '%s' found by Name", a.Artist)
			if opts.LocalOnly {
				artist.MbzID = &a.Mbid
				result = append(result, artist)
				continue
			}
			if artist.MbzID == nil {
				err := d.UpdateArtist(ctx, db.UpdateArtistOpts{
					ID:            artist.ID,
					MusicBrainzID: a.Mbid,
				})
				if err != nil {
					l.Err(err).Msg("matchArtistsByMBIDMappings: failed to update artist with MusicBrainz ID")
					return nil, fmt.Errorf("matchArtistsByMBIDMappings: %w", err)
				}
				l.Debug().Msgf("Updated artist '%s' with MusicBrainz ID", artist.Name)
			} else {
				l.Debug().Msgf("Attempted to update artist %s with MusicBrainz ID, but an existing ID was already found", artist.Name)
			}
			err = d.UpdateArtist(ctx, db.UpdateArtistOpts{ID: artist.ID, MusicBrainzID: a.Mbid})
			if err != nil {
				l.Err(err).Msgf("matchArtistsByMBIDMappings: Failed to associate artist %d with MusicBrainz ID", artist.ID)
			} else {
				artist.MbzID = &a.Mbid
			}
			result = append(result, artist)
			continue
		}
		if !errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("matchArtistsByMBIDMappings: %w", err)
		}
		if opts.LocalOnly {
			return nil, errNeedsLookup
		}

		artist, err = resolveAliasOrCreateArtist(ctx, a.Mbid, opts.ArtistNames, d, opts)
		if errors.Is(err, db.ErrCatalogChanged) {
			return nil, fmt.Errorf("matchArtistsByMBIDMappings: %w", err)
		}
		if err != nil {
			l.Warn().AnErr("error", err).Msg("matchArtistsByMBIDMappings: MusicBrainz unreachable, creating new artist with provided MusicBrainz ID mapping")

			var imgid uuid.UUID
			imgUrl, imgErr := lookupArtistImage(ctx, images.ArtistImageOpts{
				Aliases: []string{a.Artist},
				MBID:    &a.Mbid,
			})
			if imgErr == nil && imgUrl != "" {
				imgid = uuid.New()
			} else {
				l.Err(imgErr).Msgf("matchArtistsByMBIDMappings: Failed to get artist image for artist MBID %s", a.Mbid)
			}

			artist, err = saveWithAutomaticImage(ctx, imgid, imgUrl, opts.SkipCacheImage, func() (*models.Artist, error) {
				return d.SaveArtist(ctx, db.SaveArtistOpts{
					Name:          a.Artist,
					MusicBrainzID: a.Mbid,
					Image:         imgid,
					ImageSrc:      imgUrl,
					OnlyIfAbsent:  true,
				})
			})
			if err != nil {
				l.Err(err).Msgf("matchArtistsByMBIDMappings: Failed to create artist with MBID %s in database", a.Mbid)
				return nil, fmt.Errorf("matchArtistsByMBIDMappings: %w", err)
			}
		}

		result = append(result, artist)
	}

	return result, nil
}

// matchArtistsByMBID never falls back to names with LocalOnly: MusicBrainz decides first (#102).
func matchArtistsByMBID(ctx context.Context, d db.ArtistStore, opts AssociateArtistsOpts, existing []*models.Artist) ([]*models.Artist, error) {
	l := logger.FromContext(ctx)
	var result []*models.Artist

	for _, id := range opts.ArtistMbzIDs {
		if artistExistsByMbzID(id, existing) || artistExistsByMbzID(id, result) {
			l.Debug().Msgf("Artist with MusicBrainz ID %s already found, skipping...", id)
			continue
		}
		if id == uuid.Nil {
			l.Warn().Msg("Provided artist has uuid.Nil MusicBrainzID")
			return matchArtistsByNames(ctx, opts.ArtistNames, result, d, opts)
		}
		a, err := d.GetArtist(ctx, db.GetArtistOpts{
			MusicBrainzID: id,
		})
		if err == nil {
			l.Debug().Msgf("Artist '%s' found by MusicBrainz ID", a.Name)
			result = append(result, a)
			continue
		}
		if !errors.Is(err, db.ErrNotFound) {
			return nil, err
		}
		if opts.LocalOnly {
			return nil, errNeedsLookup
		}

		if len(opts.ArtistNames) < 1 {
			// MusicBrainz still gets priority; its spelling and name fallback use intact credits.
			opts.ArtistNames, err = parseAssociationArtistNames(ctx, d, opts)
			if err != nil {
				return nil, err
			}
		}

		a, err = resolveAliasOrCreateArtist(ctx, id, opts.ArtistNames, d, opts)
		if errors.Is(err, db.ErrCatalogChanged) {
			return nil, err
		}
		if err != nil {
			l.Warn().Msg("MusicBrainz unreachable, falling back to artist name matching")
			return matchArtistsByNames(ctx, opts.ArtistNames, result, d, opts)
		}

		result = append(result, a)
	}

	return result, nil
}

// resolveAliasOrCreateArtist reports ErrCatalogChanged when another writer added the artist
// during the external lookups; the caller must look it up again (#102).
// The same MBID identifies the artist for both MusicBrainz and photo lookups.
func resolveAliasOrCreateArtist(ctx context.Context, mbzID uuid.UUID, names []string, d db.ArtistStore, opts AssociateArtistsOpts) (*models.Artist, error) {
	l := logger.FromContext(ctx)

	aliases, err := opts.Mbzc.GetArtistPrimaryAliases(ctx, mbzID)
	if err != nil {
		return nil, fmt.Errorf("resolveAliasOrCreateArtist: %w", err)
	}
	l.Debug().Msgf("Got aliases %v from MusicBrainz", aliases)

	for _, alias := range aliases {
		a, err := d.GetArtist(ctx, db.GetArtistOpts{
			Name: alias,
		})
		if err == nil && (a.MbzID == nil || *a.MbzID == uuid.Nil) {
			a.MbzID = &mbzID
			l.Debug().Msgf("Alias '%s' found in DB. Associating with MusicBrainz ID...", alias)
			if updateErr := d.UpdateArtist(ctx, db.UpdateArtistOpts{ID: a.ID, MusicBrainzID: mbzID}); updateErr != nil {
				return nil, fmt.Errorf("resolveAliasOrCreateArtist: %w", updateErr)
			}
			if saveAliasErr := d.SaveArtistAliases(ctx, a.ID, aliases, "MusicBrainz"); saveAliasErr != nil {
				return nil, fmt.Errorf("resolveAliasOrCreateArtist: %w", saveAliasErr)
			}
			return a, nil
		}
	}

	canonical := aliases[0]
	for _, alias := range aliases {
		for _, name := range names {
			if strings.EqualFold(alias, name) {
				l.Debug().Msgf("Canonical name for artist is '%s'", alias)
				canonical = alias
				break
			}
		}
	}

	var imgid uuid.UUID
	imgUrl, err := lookupArtistImage(ctx, images.ArtistImageOpts{
		Aliases: aliases,
		MBID:    &mbzID,
	})
	if err == nil && imgUrl != "" {
		imgid = uuid.New()
	} else if err != nil {
		l.Warn().AnErr("error", err).Msg("Failed to get artist image from ImageSrc")
	}

	u, err := saveWithAutomaticImage(ctx, imgid, imgUrl, opts.SkipCacheImage, func() (*models.Artist, error) {
		return d.SaveArtist(ctx, db.SaveArtistOpts{
			MusicBrainzID: mbzID,
			Name:          canonical,
			Aliases:       aliases,
			Image:         imgid,
			ImageSrc:      imgUrl,
			OnlyIfAbsent:  true,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("resolveAliasOrCreateArtist: %w", err)
	}
	l.Debug().Msgf("Created artist '%s' with MusicBrainz Artist ID", canonical)
	return u, nil
}

// matchArtistsByNames creates unknown artists, except with LocalOnly (#102).
func matchArtistsByNames(ctx context.Context, names []string, existing []*models.Artist, d db.ArtistStore, opts AssociateArtistsOpts) ([]*models.Artist, error) {
	l := logger.FromContext(ctx)
	var result []*models.Artist

	for _, name := range names {
		if artistExists(name, existing) || artistExists(name, result) {
			l.Debug().Msgf("Artist '%s' already found, skipping...", name)
			continue
		}
		a, err := d.GetArtist(ctx, db.GetArtistOpts{
			Name: name,
		})
		if err == nil {
			l.Debug().Msgf("Artist '%s' found in DB", name)
			result = append(result, a)
			continue
		}
		if errors.Is(err, db.ErrNotFound) {
			if opts.LocalOnly {
				return nil, errNeedsLookup
			}
			var imgid uuid.UUID
			// Plain names do not establish which submitted MBID belongs to the artist.
			imgUrl, err := lookupArtistImage(ctx, images.ArtistImageOpts{
				Aliases: []string{name},
			})
			if err == nil && imgUrl != "" {
				imgid = uuid.New()
			} else if err != nil {
				l.Debug().AnErr("error", err).Msgf("Failed to get artist images for %s", name)
			}
			a, err = saveWithAutomaticImage(ctx, imgid, imgUrl, opts.SkipCacheImage, func() (*models.Artist, error) {
				return d.SaveArtist(ctx, db.SaveArtistOpts{Name: name, Image: imgid, ImageSrc: imgUrl, OnlyIfAbsent: true})
			})
			if err != nil {
				return nil, fmt.Errorf("matchArtistsByNames: %w", err)
			}
			l.Debug().Msgf("Created artist '%s' with artist name", name)
			result = append(result, a)
		} else {
			return nil, fmt.Errorf("matchArtistsByNames: %w", err)
		}
	}
	return result, nil
}

func artistExists(name string, artists []*models.Artist) bool {
	for _, a := range artists {
		allAliases := append(a.Aliases, a.Name)
		for _, alias := range allAliases {
			if strings.EqualFold(name, alias) {
				return true
			}
		}
	}
	return false
}
func artistExistsByMbzID(id uuid.UUID, artists []*models.Artist) bool {
	for _, a := range artists {
		if a.MbzID != nil && *a.MbzID == id {
			return true
		}
	}
	return false
}
