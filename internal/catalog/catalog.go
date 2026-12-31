// Package catalog manages the internal metadata of the catalog of music the user has submitted listens for.
// This includes artists, releases (album, single, ep, etc), and tracks, as well as ingesting
// listens submitted both via the API(s) and other methods.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

type ArtistMbidMap struct {
	Artist string
	Mbid   uuid.UUID
}

type SubmitListenOpts struct {
	// When true, skips caching the images and only stores the image url in the db
	SkipCacheImage bool

	MbzCaller          mbz.MusicBrainzCaller
	ArtistNames        []string
	Artist             string
	ArtistMbzIDs       []uuid.UUID
	ArtistMbidMappings []ArtistMbidMap
	TrackTitle         string
	RecordingMbzID     uuid.UUID
	Duration           int32 // in seconds
	ReleaseTitle       string
	ReleaseMbzID       uuid.UUID
	ReleaseGroupMbzID  uuid.UUID
	Time               time.Time
	ReceivedAt         time.Time // Captured before resolving playing-now metadata; zero uses the call time.

	UserID    int32
	ProfileID int32
	Client    string

	// NowPlayingMeta carries the validated playing_now submission beside the
	// resolved catalog identity; zero value keeps the legacy catalog-only shape.
	NowPlayingMeta listening.SubmittedMetadata

	// localOnly resolves with catalog reads alone: no external request and no write. It returns
	// exactly the track the full resolution would match, or errNeedsLookup (#102).
	localOnly bool
}

const (
	ImageSourceUserUpload = "User Upload"
)

type listenCatalogStore interface {
	db.ArtistStore
	db.AlbumStore
	db.TrackStore
}

type listenAssociation struct {
	track      *models.Track
	artists    []*models.Artist
	albumTitle string
}

// errNeedsLookup reports that a localOnly resolution would need an external source or a new entry.
var errNeedsLookup = errors.New("catalog association needs a lookup")

// publishNowPlaying publishes the playback from local reads alone: linked when the catalog already
// identifies the track, with the submitted labels otherwise (#102). It returns the version of the
// stored playback and whether this notice started it; a repeat keeps the earlier one.
func publishNowPlaying(ctx context.Context, store listenCatalogStore, opts SubmitListenOpts) (uint64, bool, error) {
	receivedAt := opts.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = time.Now()
	}
	opts.localOnly = true
	association, err := resolveListenAssociation(db.WithoutProfile(ctx), store, opts)
	if errors.Is(err, errNeedsLookup) || uncertainIdentity(err) {
		association.track = unlinkedPlaybackTrack(opts)
	} else if err != nil {
		return 0, false, err
	}
	version, outcome := setNowPlaying(opts.ProfileID, association.track, opts.Time, receivedAt, opts.NowPlayingMeta, submittedIdentity(opts))
	if outcome == playbackLinkable {
		linkNowPlaying(opts.ProfileID, version, association.track)
	}
	return version, outcome == playbackStarted, nil
}

// uncertainIdentity marks results that keep the submitted labels instead of guessing a track.
func uncertainIdentity(err error) bool {
	return errors.Is(err, db.ErrUncertainAlbum) || errors.Is(err, db.ErrAmbiguousTrack) || errors.Is(err, db.ErrTrackIdentityConflict)
}

// submittedArtistNames lists the credits shown while the playback has no catalog track.
func submittedArtistNames(opts SubmitListenOpts) []string {
	if len(opts.ArtistNames) == 0 && opts.Artist != "" {
		return []string{opts.Artist}
	}
	return opts.ArtistNames
}

// submittedIdentity keeps what a repeated notice is compared with, linked or not (#102).
func submittedIdentity(opts SubmitListenOpts) listening.SubmittedIdentity {
	return listening.SubmittedIdentity{
		Title: opts.TrackTitle, Album: opts.ReleaseTitle, Artists: strings.Join(submittedArtistNames(opts), "\x00"),
		RecordingID: opts.RecordingMbzID, ReleaseID: opts.ReleaseMbzID,
	}
}

// unlinkedPlaybackTrack carries display metadata without catalog IDs or links.
func unlinkedPlaybackTrack(opts SubmitListenOpts) *models.Track {
	names := submittedArtistNames(opts)
	artists := make([]models.SimpleArtist, 0, len(names))
	for _, name := range names {
		artists = append(artists, models.SimpleArtist{Name: name})
	}
	return &models.Track{Title: opts.TrackTitle, AlbumTitle: opts.ReleaseTitle, Artists: artists, Duration: opts.Duration}
}

// playbackLifetime is the time a playback stays live after its start. It has the same source as
// the reported duration (ISSUE-393): the submitted one, else the catalog's, else 10 minutes.
func playbackLifetime(meta listening.SubmittedMetadata, catalogDuration int32) time.Duration {
	if seconds := meta.Duration(catalogDuration); seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return 10 * time.Minute
}

// playbackOutcome tells what a notice did to the live playback of its profile.
type playbackOutcome int

const (
	playbackStarted  playbackOutcome = iota // It is now the live playback.
	playbackKept                            // It repeated the live one, or arrived after a newer notice.
	playbackLinkable                        // It repeated an unlinked one whose track is now in the catalog.
)

// setNowPlaying publishes a new playback. As in listenbrainz-server, a repeated
// notification for the track that is still live is ignored: start, deadline,
// metadata and token stay (ISSUE-393). Explicit implausible timestamps fall back
// to receipt time. A notice received before the live one never replaces it, whatever the order in
// which their local reads end (#102). It returns the version of the live playback.
func setNowPlaying(profile int32, track *models.Track, requestedAt, receivedAt time.Time, meta listening.SubmittedMetadata, submitted listening.SubmittedIdentity) (uint64, playbackOutcome) {
	const futureTolerance = 5 * time.Second
	lifetime := playbackLifetime(meta, track.Duration)
	startedAt := receivedAt
	if !requestedAt.IsZero() && !requestedAt.After(receivedAt.Add(futureTolerance)) && !requestedAt.Before(receivedAt.Add(-lifetime)) {
		startedAt = requestedAt
	}
	outcome := playbackKept
	keep := func(value any) bool {
		previous, ok := value.(listening.NowPlayingEntry)
		if !ok {
			return false
		}
		if previous.ReceivedAt.After(receivedAt) {
			return true
		}
		if previous.TrackID != 0 && track.ID != 0 {
			return previous.TrackID == track.ID
		}
		// One of them has no catalog ID, before or after linking: compare what the player declared (#102).
		if !previous.Submitted.SamePlayback(submitted) {
			return false
		}
		if previous.TrackID == 0 && track.ID != 0 {
			// With the catalog duration the earlier playback may be over; then this notice starts another.
			if !receivedAt.Before(previous.StartedAt.Add(playbackLifetime(previous.Metadata, track.Duration))) {
				return false
			}
			outcome = playbackLinkable
		}
		return true
	}
	entry := listening.NowPlayingEntry{TrackID: track.ID, StartedAt: startedAt, ReceivedAt: receivedAt, Metadata: meta, Submitted: submitted}
	if track.ID == 0 {
		entry.UnlinkedTrack = track
	}
	version, written := memkv.Store.SetUnless(listening.NowPlayingKey(profile), keep, entry, startedAt.Add(lifetime))
	// Signal live streams outside the store lock (ISSUE-084), only on a change.
	if written {
		listening.Notify(profile)
		return version, playbackStarted
	}
	return version, outcome
}

// linkNowPlaying gives a live playback its catalog track (#102). It only changes the exact playback
// observed as version, so a result that arrives after another track, a stop or the expiry does
// nothing. The start time stays. The deadline follows the duration now shown: a duration first known
// here moves it to start plus duration, and a playback already past that point ends at once.
func linkNowPlaying(profile int32, version uint64, track *models.Track) {
	key := listening.NowPlayingKey(profile)
	value, current, expiresAt, ok := memkv.Store.GetExpiringVersioned(key)
	entry, valid := value.(listening.NowPlayingEntry)
	if !ok || !valid || current != version {
		return
	}
	deadline := entry.StartedAt.Add(playbackLifetime(entry.Metadata, track.Duration))
	if entry.TrackID == track.ID && deadline.Equal(expiresAt) {
		return
	}
	entry.TrackID, entry.UnlinkedTrack = track.ID, nil
	if memkv.Store.ReplaceVersion(key, version, entry, deadline) {
		listening.Notify(profile)
	}
}

// resolveListenAssociation resolves shared catalog identity. It holds no lock during external
// lookups; a creation that lost to another writer reports db.ErrCatalogChanged (#102).
// The caller owns validation and any listen or now-playing write.
func resolveListenAssociation(ctx context.Context, store listenCatalogStore, opts SubmitListenOpts) (listenAssociation, error) {
	l := logger.FromContext(ctx)
	// Expected outcomes, handled by the caller, are not logged as failures (#102).
	failed := func(what string, err error) (listenAssociation, error) {
		if !errors.Is(err, errNeedsLookup) && !errors.Is(err, db.ErrCatalogChanged) && ctx.Err() == nil {
			l.Err(err).Msgf("Failed to associate %s to listen", what)
		}
		return listenAssociation{}, fmt.Errorf("SubmitListen: %w", err)
	}

	artists, err := AssociateArtists(
		ctx,
		store,
		AssociateArtistsOpts{
			ArtistMbzIDs:   opts.ArtistMbzIDs,
			ArtistNames:    opts.ArtistNames,
			ArtistName:     opts.Artist,
			ArtistMbidMap:  opts.ArtistMbidMappings,
			Mbzc:           opts.MbzCaller,
			TrackTitle:     opts.TrackTitle,
			SkipCacheImage: opts.SkipCacheImage,
			LocalOnly:      opts.localOnly,
		})
	if err != nil {
		return failed("artists", err)
	} else if len(artists) < 1 {
		l.Debug().Msg("Failed to associate any artists to release")
	}

	artistIDs := make([]int32, len(artists))

	for i, artist := range artists {
		artistIDs[i] = artist.ID
		l.Debug().Any("artist", artist).Msg("Matched listen to artist")
	}
	rg, err := AssociateAlbum(ctx, store, AssociateAlbumOpts{
		ReleaseMbzID:      opts.ReleaseMbzID,
		ReleaseGroupMbzID: opts.ReleaseGroupMbzID,
		ReleaseName:       opts.ReleaseTitle,
		TrackName:         opts.TrackTitle,
		Mbzc:              opts.MbzCaller,
		Artists:           artists,
		SkipCacheImage:    opts.SkipCacheImage,
		LocalOnly:         opts.localOnly,
	})
	if err != nil {
		return failed("release group", err)
	}
	l.Debug().Any("album", rg).Msg("Matched listen to release")

	// ensure artists are associated with release group
	if !opts.localOnly {
		if err := store.AddArtistsToAlbum(ctx, db.AddArtistsToAlbumOpts{
			Derived:   true, // Track metadata must not promote an album credit to independent.
			ArtistIDs: artistIDs,
			AlbumID:   rg.ID,
		}); err != nil {
			return listenAssociation{}, fmt.Errorf("SubmitListen: associate album artists: %w", err)
		}
	}

	track, err := AssociateTrack(ctx, store, AssociateTrackOpts{
		ArtistIDs:  artistIDs,
		AlbumID:    rg.ID,
		TrackMbzID: opts.RecordingMbzID,
		TrackName:  opts.TrackTitle,
		Duration:   opts.Duration,
		Mbzc:       opts.MbzCaller,
		LocalOnly:  opts.localOnly,
	})
	if err != nil {
		return failed("track", err)
	}
	l.Debug().Any("track", track).Msg("Matched listen to track")

	// A missing duration needs a write or MusicBrainz, so it is left to the background (#102).
	if track.Duration == 0 && !opts.localOnly {
		if opts.Duration != 0 {
			l.Debug().Msg("Updating duration using request information")
			err := store.UpdateTrack(ctx, db.UpdateTrackOpts{
				ID:       track.ID,
				Duration: opts.Duration,
			})
			if err != nil {
				l.Err(err).Msgf("Failed to update duration for track %d", track.ID)
			} else {
				l.Debug().Msgf("Duration updated to %d for track '%s'", opts.Duration, track.Title)
			}
		} else if track.MbzID != nil && *track.MbzID != uuid.Nil {
			l.Debug().Msg("Attempting to update duration using MusicBrainz ID")
			mbztrack, err := opts.MbzCaller.GetTrack(ctx, *track.MbzID)
			if err != nil {
				l.Err(err).Msg("Failed to make request to MusicBrainz")
			} else {
				// An unusable length is 0, which leaves the track without one (#91).
				duration := mbztrack.DurationSeconds()
				err = store.UpdateTrack(ctx, db.UpdateTrackOpts{
					ID:       track.ID,
					Duration: duration,
				})
				if err != nil {
					l.Err(err).Msgf("Failed to update duration for track %d", track.ID)
				} else {
					l.Debug().Msgf("Duration updated to %d for track '%s'", duration, track.Title)
					// Now-playing expiry must see the duration that later reads report (ISSUE-393).
					track.Duration = duration
				}
			}
		}
	}

	return listenAssociation{track: track, artists: artists, albumTitle: rg.Title}, nil
}
