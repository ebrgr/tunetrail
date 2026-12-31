// Package catalog manages the internal metadata of the catalog of music the user has submitted listens for.
// This includes artists, releases (album, single, ep, etc), and tracks, as well as ingesting
// listens submitted both via the API(s) and other methods.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

type ArtistMbidMap struct {
	Artist string
	Mbid   uuid.UUID
}

// SubmitListenOpts carries one listen of a file importer.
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

	UserID    int32
	ProfileID int32
	Client    string
}

const (
	ImageSourceUserUpload = "User Upload"
)

// PlaybackStore is the catalog as playing now uses it. Identification and creation belong to the rules of
// the history, which the store applies to both (#152).
type PlaybackStore interface {
	db.ArtistStore
	db.AlbumStore
	db.TrackStore
	ImageRecord(ctx context.Context, kind string, id int32) (db.ImageRecord, error)
	// IdentifyPlayback answers from local reads alone; zero means that no track is certain yet.
	IdentifyPlayback(ctx context.Context, profile int32, snapshot ingest.Snapshot) (int32, error)
	// ResolvePlayback asks MusicBrainz and creates an unknown track, or reports db.ErrUncertainPlayback.
	ResolvePlayback(ctx context.Context, profile int32, snapshot ingest.Snapshot, client mbz.MusicBrainzCaller) (db.PlaybackResolution, error)
	// ConfirmArtist stores a MusicBrainz ID that MusicBrainz itself related to the artist's name.
	ConfirmArtist(ctx context.Context, artist int32, id uuid.UUID, names []string) (bool, error)
}

// PlaybackNotice is one playing-now submission.
type PlaybackNotice struct {
	ProfileID  int32
	Snapshot   ingest.Snapshot // The same reading of the submission that a listen stores (#152).
	Time       time.Time       // Start declared by the player, zero when absent.
	ReceivedAt time.Time       // Captured before any lookup; zero uses the call time.
	Metadata   listening.SubmittedMetadata
}

// publishNowPlaying publishes the playback from local reads alone: linked when the history rules already
// identify the track, with the submitted labels otherwise (#102, #152). It reports whether this notice
// started the playback; a repeat keeps the earlier one.
func publishNowPlaying(ctx context.Context, store PlaybackStore, notice PlaybackNotice) (playbackJob, bool, error) {
	if notice.ReceivedAt.IsZero() {
		notice.ReceivedAt = time.Now()
	}
	ctx = db.WithoutProfile(ctx)
	track := unlinkedPlaybackTrack(notice.Snapshot)
	id, err := store.IdentifyPlayback(ctx, notice.ProfileID, notice.Snapshot)
	if err != nil {
		return playbackJob{}, false, fmt.Errorf("identify the playback: %w", err)
	}
	if id != 0 {
		known, err := store.GetTrack(ctx, db.GetTrackOpts{ID: id, AllowUnplayed: true})
		if err == nil {
			track = known
		} else if !errors.Is(err, db.ErrNotFound) { // Merged or deleted since the identification.
			return playbackJob{}, false, fmt.Errorf("read the identified track: %w", err)
		}
	}
	job := playbackJob{notice: notice}
	var outcome playbackOutcome
	job.version, outcome = setNowPlaying(notice.ProfileID, track, notice.Time, notice.ReceivedAt, notice.Metadata, submittedIdentity(notice.Snapshot))
	if outcome == playbackLinkable {
		linkRepeatedPlayback(notice.ProfileID, job.version, track)
	}
	return job, outcome == playbackStarted, nil
}

// submittedIdentity keeps what a repeated notice is compared with, linked or not (#102). The position and
// the release track ID tell two tracks with one title apart, as they do in the history (#152).
func submittedIdentity(s ingest.Snapshot) listening.SubmittedIdentity {
	declared := func(values ...string) uuid.UUID {
		for _, value := range values {
			if id, err := uuid.Parse(value); err == nil {
				return id
			}
		}
		return uuid.Nil
	}
	return listening.SubmittedIdentity{
		Title: s.Title, Album: s.Release, Artists: strings.Join(s.ArtistCreditNames(), "\x00"),
		RecordingID: declared(s.Recording, s.MappedRecording), ReleaseID: declared(s.ReleaseMBID, s.MappedReleaseMBID),
		TrackID: declared(s.TrackMBID), Disc: s.DiscNumber, Position: s.TrackNumber,
	}
}

// unlinkedPlaybackTrack carries the received labels without catalog IDs or links.
func unlinkedPlaybackTrack(s ingest.Snapshot) *models.Track {
	names := s.ArtistCreditNames()
	artists := make([]models.SimpleArtist, 0, len(names))
	for _, name := range names {
		artists = append(artists, models.SimpleArtist{Name: name})
	}
	return &models.Track{Title: s.Title, AlbumTitle: s.Release, Artists: artists, Duration: int32(max(0, min(s.DurationMS/1000, math.MaxInt32)))}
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
		// Compare what the player declared: the background may have linked another track than the local
		// reads find, or none (#102, #152). Different declarations of one catalog track are also a repeat.
		if !previous.Submitted.SamePlayback(submitted) {
			return previous.TrackID != 0 && previous.TrackID == track.ID
		}
		if previous.TrackID == 0 && track.ID != 0 && !previous.Uncertain {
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

// linkRepeatedPlayback links the exact playback observed as version to a track that reached the catalog
// after it started (#102).
func linkRepeatedPlayback(profile int32, version uint64, track *models.Track) {
	entry, current, expiresAt, ok := livePlayback(profile)
	if ok && current == version {
		replacePlayback(profile, version, entry, expiresAt, track, false)
	}
}

// linkNowPlaying gives the playback of a notice its catalog track, or takes a wrong one away when track has
// no ID: the history rules left it uncertain, and a repeat must not link it again (#102, #152). A result
// that arrives after another track, a stop or the expiry does nothing. The start time stays. The deadline
// follows the duration now shown: a duration first known here moves it to start plus duration, and a
// playback already past that point ends at once. A new cover refreshes a playback that a repeat linked first.
func linkNowPlaying(notice PlaybackNotice, track *models.Track, newCover bool) {
	submitted := submittedIdentity(notice.Snapshot)
	for {
		entry, version, expiresAt, ok := livePlayback(notice.ProfileID)
		if !ok || !entry.ReceivedAt.Equal(notice.ReceivedAt) || entry.Submitted != submitted {
			return
		}
		entry.Uncertain = track.ID == 0
		if replacePlayback(notice.ProfileID, version, entry, expiresAt, track, newCover) {
			return
		}
		// A repeat linked the same playback in between; read it again.
	}
}

// livePlayback reads the live playback of a profile with its version and deadline.
func livePlayback(profile int32) (listening.NowPlayingEntry, uint64, time.Time, bool) {
	value, version, expiresAt, ok := memkv.Store.GetExpiringVersioned(listening.NowPlayingKey(profile))
	entry, valid := value.(listening.NowPlayingEntry)
	return entry, version, expiresAt, ok && valid
}

// replacePlayback stores the track in the observed entry and wakes the streams when what they show changes.
// It reports false when another write came first.
func replacePlayback(profile int32, version uint64, entry listening.NowPlayingEntry, expiresAt time.Time, track *models.Track, refresh bool) bool {
	deadline := entry.StartedAt.Add(playbackLifetime(entry.Metadata, track.Duration))
	if entry.TrackID == track.ID && !entry.Uncertain && !refresh && deadline.Equal(expiresAt) {
		return true
	}
	entry.TrackID, entry.UnlinkedTrack = track.ID, nil
	if track.ID == 0 {
		entry.UnlinkedTrack = track
	}
	if !memkv.Store.ReplaceVersion(listening.NowPlayingKey(profile), version, entry, deadline) {
		return false
	}
	listening.Notify(profile)
	return true
}
