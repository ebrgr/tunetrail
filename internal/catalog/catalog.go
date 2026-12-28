// Package catalog manages the internal metadata of the catalog of music the user has submitted listens for.
// This includes artists, releases (album, single, ep, etc), and tracks, as well as ingesting
// listens submitted both via the API(s) and other methods.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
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

var submitListenGate = make(chan struct{}, 1)

// LockAssociations serializes read-then-create catalog operations with cancellation.
func LockAssociations(ctx context.Context) (func(), error) {
	select {
	case submitListenGate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-submitListenGate
		return nil, err
	}
	return func() { <-submitListenGate }, nil
}

// PublishNowPlaying resolves the displayed track separately from historical admission.
func PublishNowPlaying(ctx context.Context, store listenCatalogStore, opts SubmitListenOpts) error {
	receivedAt := opts.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = time.Now()
	}
	unlock, err := LockAssociations(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	association, err := resolveListenAssociation(db.WithoutProfile(ctx), store, opts)
	// Uncertain identities still have a timed playback snapshot with the submitted labels.
	if errors.Is(err, db.ErrUncertainAlbum) || errors.Is(err, db.ErrAmbiguousTrack) {
		association.track = unlinkedPlaybackTrack(opts)
	} else if err != nil {
		return err
	}
	setNowPlaying(opts.ProfileID, association.track, opts.Time, receivedAt, opts.NowPlayingMeta)
	return nil
}

// unlinkedPlaybackTrack carries display metadata without catalog IDs or links.
func unlinkedPlaybackTrack(opts SubmitListenOpts) *models.Track {
	names := opts.ArtistNames
	if len(names) == 0 && opts.Artist != "" {
		names = []string{opts.Artist}
	}
	artists := make([]models.SimpleArtist, 0, len(names))
	for _, name := range names {
		artists = append(artists, models.SimpleArtist{Name: name})
	}
	return &models.Track{Title: opts.TrackTitle, AlbumTitle: opts.ReleaseTitle, Artists: artists, Duration: opts.Duration}
}

// setNowPlaying publishes a new playback. As in listenbrainz-server, a repeated
// notification for the track that is still live is ignored: start, deadline,
// metadata and token stay (ISSUE-393). Explicit implausible timestamps fall back
// to receipt time.
func setNowPlaying(profile int32, track *models.Track, requestedAt, receivedAt time.Time, meta listening.SubmittedMetadata) {
	const futureTolerance = 5 * time.Second
	duration := 10 * time.Minute
	// Same source as the reported duration (ISSUE-393).
	if seconds := meta.Duration(track.Duration); seconds > 0 {
		duration = time.Duration(seconds) * time.Second
	}
	startedAt := receivedAt
	if !requestedAt.IsZero() && !requestedAt.After(receivedAt.Add(futureTolerance)) && !requestedAt.Before(receivedAt.Add(-duration)) {
		startedAt = requestedAt
	}
	sameTrack := func(value any) bool {
		previous, ok := value.(listening.NowPlayingEntry)
		if !ok || previous.TrackID != track.ID {
			return false
		}
		if track.ID != 0 {
			return true
		}
		// Unlinked notices share no ID. Compare the submitted labels before treating one as a repeat.
		p := previous.UnlinkedTrack
		return p != nil && p.Title == track.Title && p.AlbumTitle == track.AlbumTitle && slices.Equal(p.Artists, track.Artists)
	}
	entry := listening.NowPlayingEntry{TrackID: track.ID, StartedAt: startedAt, Metadata: meta}
	if track.ID == 0 {
		entry.UnlinkedTrack = track
	}
	// Signal live streams outside the store lock (ISSUE-084), only on a change.
	if memkv.Store.SetUnless(fmt.Sprintf("now-playing:%d", profile), sameTrack, entry, startedAt.Add(duration)) {
		listening.Notify(profile)
	}
}

// resolveListenAssociation resolves shared catalog identity under the caller's
// association lock. The caller owns validation and any listen or now-playing write.
func resolveListenAssociation(ctx context.Context, store listenCatalogStore, opts SubmitListenOpts) (listenAssociation, error) {
	l := logger.FromContext(ctx)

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
		})
	if err != nil {
		l.Err(err).Msg("Failed to associate artists to listen")
		return listenAssociation{}, fmt.Errorf("SubmitListen: %w", err)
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
	})
	if err != nil {
		l.Error().Err(err).Msg("Failed to associate release group to listen")
		return listenAssociation{}, fmt.Errorf("SubmitListen: %w", err)
	}
	l.Debug().Any("album", rg).Msg("Matched listen to release")

	// ensure artists are associated with release group
	if err := store.AddArtistsToAlbum(ctx, db.AddArtistsToAlbumOpts{
		Derived:   true, // Track metadata must not promote an album credit to independent.
		ArtistIDs: artistIDs,
		AlbumID:   rg.ID,
	}); err != nil {
		return listenAssociation{}, fmt.Errorf("SubmitListen: associate album artists: %w", err)
	}

	track, err := AssociateTrack(ctx, store, AssociateTrackOpts{
		ArtistIDs:  artistIDs,
		AlbumID:    rg.ID,
		TrackMbzID: opts.RecordingMbzID,
		TrackName:  opts.TrackTitle,
		Duration:   opts.Duration,
		Mbzc:       opts.MbzCaller,
	})
	if err != nil {
		l.Error().Err(err).Msg("Failed to associate track to listen")
		return listenAssociation{}, fmt.Errorf("SubmitListen: %w", err)
	}
	l.Debug().Any("track", track).Msg("Matched listen to track")

	if track.Duration == 0 {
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

var (
	// Bracketed feat patterns
	bracketFeatPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\([fF]eat\. ([^)]*)\)`),
		regexp.MustCompile(`(?i)\[[fF]eat\. ([^\]]*)\]`),
	}
	// Inline feat (not in brackets)
	inlineFeatPattern = regexp.MustCompile(`(?i)[fF]eat\. ([^()\[\]]+)$`)

	// Delimiters only used inside feat. sections. "and" counts only as a separate word, so
	// "Timbaland" stays whole, and a mark followed by "and" is a single separator, as in
	// "A, B, and C" (#70). \p{Z} adds the Unicode spaces that \s leaves out.
	featSplitDelimiters = regexp.MustCompile(`(?i)[\s\p{Z}]*[,&·](?:[\s\p{Z}]*and[\s\p{Z}]+|[\s\p{Z}]*)|[\s\p{Z}]+and[\s\p{Z}]+`)
)

// ParseArtists extracts all contributing artist names from the artist and title strings.
// Featured names are split by featSplitDelimiters, which keeps "and" inside a name (#70).
func ParseArtists(artist string, title string, addlSeparators []*regexp.Regexp) []string {
	seen := make(map[string]struct{})
	var out []string

	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, exists := seen[name]; !exists {
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}

	// Extract bracketed features from artist
	for _, re := range bracketFeatPatterns {
		if matches := re.FindStringSubmatch(artist); matches != nil {
			artist = strings.Replace(artist, matches[0], "", 1)
			for _, name := range featSplitDelimiters.Split(matches[1], -1) {
				add(name)
			}
		}
	}
	// Extract inline feat. from artist
	if matches := inlineFeatPattern.FindStringSubmatch(artist); matches != nil {
		artist = strings.Replace(artist, matches[0], "", 1)
		for _, name := range featSplitDelimiters.Split(matches[1], -1) {
			add(name)
		}
	}

	// Add base artist(s)
	l1 := len(out)
	for _, re := range addlSeparators {
		for _, name := range re.Split(artist, -1) {
			if name == artist {
				continue
			}
			add(name)
		}
	}
	// Only add the full artist string if no splitters were matched
	if l1 == len(out) {
		add(artist)
	}

	// Extract features from title
	for _, re := range bracketFeatPatterns {
		if matches := re.FindStringSubmatch(title); matches != nil {
			for _, name := range featSplitDelimiters.Split(matches[1], -1) {
				add(name)
			}
		}
	}
	if matches := inlineFeatPattern.FindStringSubmatch(title); matches != nil {
		for _, name := range featSplitDelimiters.Split(matches[1], -1) {
			add(name)
		}
	}

	return out
}
