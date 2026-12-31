package listening

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imageurl"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

// SubmittedMetadata carries the playing_now submission that the public
// now-playing endpoint echoes back, exactly like upstream ListenBrainz echoes
// what the client sent. TrackMeta keeps the whole track_metadata object
// verbatim, including every additional_info and mbid_mapping key; its size is
// bounded by the per-submission limit the ingestion endpoint already enforces.
type SubmittedMetadata struct {
	TrackMeta json.RawMessage
}

// NowPlayingEntry stores one live playback independently of recorded history.
type NowPlayingEntry struct {
	TrackID       int32
	UnlinkedTrack *models.Track // Submitted labels when there is no catalog association.
	StartedAt     time.Time
	ReceivedAt    time.Time // Orders notices whose requests overlap (#102).
	Metadata      SubmittedMetadata
	Submitted     SubmittedIdentity // Kept after linking, to recognize a repeat (#102).
	Uncertain     bool              // The history rules left the track undecided, so a repeat does not link it (#152).
}

// SubmittedIdentity is what the player declared about the track, before any catalog association.
type SubmittedIdentity struct {
	Title, Album           string
	Artists                string // Credited names joined with NUL, which keeps the value comparable.
	RecordingID, ReleaseID uuid.UUID
	TrackID                uuid.UUID // The track within its release.
	Disc, Position         int
}

// SamePlayback reports whether two notices declare the same track: equal labels and no
// MusicBrainz ID or position that differs in both (#102, #152).
func (s SubmittedIdentity) SamePlayback(other SubmittedIdentity) bool {
	conflict := func(a, b uuid.UUID) bool { return a != uuid.Nil && b != uuid.Nil && a != b }
	moved := func(a, b int) bool { return a > 0 && b > 0 && a != b }
	return s.Title != "" && s.Title == other.Title && s.Album == other.Album && s.Artists == other.Artists &&
		!conflict(s.RecordingID, other.RecordingID) && !conflict(s.ReleaseID, other.ReleaseID) &&
		!conflict(s.TrackID, other.TrackID) && !moved(s.Disc, other.Disc) && !moved(s.Position, other.Position)
}

type NowPlaying struct {
	Token            string            `json:"-"` // Revision of the exact snapshot read for HTML.
	StartedAt        int64             `json:"started_at,omitempty"`
	CurrentlyPlaying bool              `json:"currently_playing"`
	Track            models.Track      `json:"track"`
	Submitted        SubmittedMetadata `json:"-"`
}

// DisplayInfo returns the release name and duration (seconds) shown for this playback,
// preferring what the player submitted over the shared catalog (ISSUE-389).
// The album page and the network display route share it so they cannot diverge.
func (n NowPlaying) DisplayInfo() (album string, duration int32) {
	album = strings.TrimSpace(n.Track.AlbumTitle)
	// The legacy catalog synthesizes a release from the track title when none was sent.
	// Omit that ambiguous fallback unless this submission explicitly names the release.
	if album == strings.TrimSpace(n.Track.Title) {
		album = ""
	}
	if name := strings.TrimSpace(n.Submitted.fields().Release); name != "" {
		album = name
	}
	return album, n.Submitted.Duration(n.Track.Duration)
}

// Duration returns the playback length in seconds: the submitted one when positive,
// otherwise the catalog's. Zero means unknown. The cache expiry and the reported
// duration both come from here, so they cannot disagree (ISSUE-393).
func (m SubmittedMetadata) Duration(catalog int32) int32 {
	info := m.fields().Info
	if info.Duration > 0 {
		return info.Duration
	}
	if info.DurationMs >= 1000 {
		return info.DurationMs / 1000
	}
	return max(catalog, 0)
}

// submittedFields are the parts of the submission that override the catalog.
type submittedFields struct {
	Release string `json:"release_name"`
	Info    struct {
		Duration         int32  `json:"duration"`
		DurationMs       int32  `json:"duration_ms"`
		SubmissionClient string `json:"submission_client"` // Owner check on deletion (ISSUE-394).
	} `json:"additional_info"`
}

// fields decodes the overrides. Invalid cached JSON degrades to catalog data
// (ISSUE-393); ingestion normally validates it.
func (m SubmittedMetadata) fields() submittedFields {
	var fields submittedFields
	if json.Unmarshal(m.TrackMeta, &fields) != nil {
		return submittedFields{}
	}
	return fields
}

// ClearNowPlaying ends the live playback of one profile and wakes its streams
// (ISSUE-394). As in listenbrainz-server, a nonempty client only protects an entry
// that names a different submission_client: it reports false and keeps that entry.
// It reports true when the entry was removed or nothing was playing.
func ClearNowPlaying(profile int32, client string) bool {
	key := NowPlayingKey(profile)
	for {
		value, version, ok := memkv.Store.GetVersioned(key)
		if !ok {
			return true
		}
		if entry, valid := value.(NowPlayingEntry); valid && client != "" {
			if owner := entry.Metadata.fields().Info.SubmissionClient; owner != "" && owner != client {
				return false
			}
		}
		// A concurrent submission replaced the checked entry; check the new one.
		if memkv.Store.DeleteVersion(key, version) {
			Notify(profile)
			return true
		}
	}
}

// NowPlayingKey names the live playback of one profile in the in-memory store.
func NowPlayingKey(profile int32) string { return fmt.Sprintf("now-playing:%d", profile) }

// ReadNowPlaying pairs the token with the submitted snapshot and clears only the stale entry observed.
func ReadNowPlaying(ctx context.Context, s db.TrackStore) (NowPlaying, error) {
	key := NowPlayingKey(db.ProfileID(ctx))
	value, version, ok := memkv.Store.GetVersioned(key)
	if !ok {
		return NowPlaying{Token: "none"}, nil
	}
	entry, ok := value.(NowPlayingEntry)
	if !ok {
		return NowPlaying{}, fmt.Errorf("invalid now-playing cache value")
	}
	// An unlinked snapshot stays live until expiry without a catalog read.
	if entry.UnlinkedTrack != nil {
		track := *entry.UnlinkedTrack
		track.Image = imageurl.List(ctx, nil)
		return NowPlaying{Token: playbackToken(version), CurrentlyPlaying: true, Track: track, StartedAt: entry.StartedAt.Unix(), Submitted: entry.Metadata}, nil
	}
	track, err := s.GetTrack(ctx, db.GetTrackOpts{ID: entry.TrackID, AllowUnplayed: true})
	if errors.Is(err, db.ErrNotFound) {
		// Only a real removal wakes live streams (ISSUE-084).
		if memkv.Store.DeleteVersion(key, version) {
			Notify(db.ProfileID(ctx))
		}
		return NowPlaying{Token: "none"}, nil
	}
	if err != nil {
		return NowPlaying{}, err
	}
	return NowPlaying{Token: playbackToken(version), CurrentlyPlaying: true, Track: *track, StartedAt: entry.StartedAt.Unix(), Submitted: entry.Metadata}, nil
}
