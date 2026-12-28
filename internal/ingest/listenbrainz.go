package ingest

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/google/uuid"
)

// ListenBrainzSnapshot allowlists declared origin evidence and strips credentials from its bounded URL.
func ListenBrainzSnapshot(meta listenbrainz.LbzTrackMeta) Snapshot {
	info := meta.AdditionalInfo
	s := Snapshot{Artist: meta.ArtistName, Title: meta.TrackName, Release: meta.ReleaseName,
		// A comma-joined credit splits only when Spotify artist IDs confirm the count (ISSUE-299).
		ArtistNames: meta.InferredArtistNames(), DurationMS: int64(max(info.DurationMs, 0)), Client: info.SubmissionClient,
		ClientVersion: info.SubmissionClientVersion,
		MediaPlayer:   info.MediaPlayer, SubmissionClient: info.SubmissionClient,
		MusicService: info.MusicService, MusicServiceName: info.MusicServiceName,
		OriginalSubmissionClient: info.OriginalSubmissionClient, OriginURL: SafeOriginURL(info.OriginURL)}
	// Prefer seconds when both units provide a usable playback time.
	s.DurationPlayed = listenBrainzPlayedSeconds(info.DurationPlayed, 1)
	if s.DurationPlayed == nil {
		s.DurationPlayed = listenBrainzPlayedSeconds(info.DurationPlayedMs, 1000)
	}
	s.DiscNumber = listenBrainzPosition(info.DiscNumber)
	s.TrackNumber = listenBrainzPosition(info.TrackNumber)
	if id, err := uuid.Parse(info.TrackMBID); err == nil && id != uuid.Nil {
		s.TrackMBID = id.String()
	}
	s.MBIDSource, s.MBIDDeclaredAt = DeclaredMBIDProvenance(info.MBIDSource, info.MBIDDeclaredAt)
	// Navidrome sends one slot per named credit, including empty slots.
	s.ArtistMBIDs = artistMBIDSlots(info.ArtistMBIDs)
	s.MappedArtistMBIDs = artistMBIDSlots(meta.MBIDMapping.ArtistMBIDs)
	for _, credit := range meta.MBIDMapping.Artists {
		if id, err := uuid.Parse(credit.ArtistMBID); err == nil && credit.ArtistName != "" {
			s.ArtistMbidMappings = append(s.ArtistMbidMappings, ArtistMapping{Name: credit.ArtistName, MBID: id.String()})
		}
	}
	if id, err := uuid.Parse(info.ReleaseGroupMBID); err == nil {
		s.ReleaseGroupMBID = id.String()
	}
	// A length below zero in a file is unknown, like a missing one; the API refuses it earlier (#91).
	if info.Duration > 0 {
		s.DurationMS = int64(info.Duration) * 1000
	}
	// Preserve the historical client grouping while retaining both source declarations.
	if info.MediaPlayer != "" {
		s.Client = info.MediaPlayer
	}
	if id, err := uuid.Parse(info.RecordingMBID); err == nil {
		s.Recording = id.String()
	}
	if id, err := uuid.Parse(meta.MBIDMapping.RecordingMBID); err == nil {
		s.MappedRecording = id.String()
	}
	if id, err := uuid.Parse(info.ReleaseMBID); err == nil {
		s.ReleaseMBID = id.String()
	}
	if id, err := uuid.Parse(meta.MBIDMapping.ReleaseMBID); err == nil {
		s.MappedReleaseMBID = id.String()
	}
	return s
}

// listenBrainzPlayedSeconds accepts numeric JSON and numeric strings, ignoring other values.
func listenBrainzPlayedSeconds(raw json.RawMessage, unitsPerSecond float64) *int64 {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil
		}
		text = strings.TrimSpace(text)
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil
	}
	return PlayedSeconds(value / unitsPerSecond)
}

// PlayedSeconds truncates a measurement to whole seconds. Zero (including less than one second), a negative
// value, NaN and anything above MaxInt32 mean "unknown" and return nil, so the track length is used instead.
func PlayedSeconds(seconds float64) *int64 {
	if !(seconds >= 1 && seconds <= math.MaxInt32) {
		return nil
	}
	value := int64(seconds)
	return &value
}

// artistMBIDSlots retains identifiers at their original positions and blanks invalid slots.
func artistMBIDSlots(values []string) []string {
	var ids []string
	for i, value := range values {
		if id, err := uuid.Parse(value); err == nil {
			if ids == nil {
				ids = make([]string, len(values))
			}
			ids[i] = id.String()
		}
	}
	return ids
}

// listenBrainzPosition accepts integer positions sent either as JSON strings or numbers.
func listenBrainzPosition(raw []byte) int {
	value, err := strconv.Atoi(strings.Trim(string(raw), `"`))
	if err != nil || value < 1 {
		return 0
	}
	return value
}
