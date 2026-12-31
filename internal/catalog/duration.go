package catalog

import (
	"context"
	"errors"
	"fmt"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

func BackfillTrackDurationsFromMusicBrainz(
	ctx context.Context,
	store db.TrackStore,
	mbzCaller mbz.MusicBrainzCaller,
) error {
	l := logger.FromContext(ctx)
	l.Info().Msg("BackfillTrackDurationsFromMusicBrainz: Starting backfill of track durations from MusicBrainz")

	start, err := store.RandomTrackWithNoDuration(ctx)
	if err != nil {
		return fmt.Errorf("BackfillTrackDurationsFromMusicBrainz: failed to choose where to start: %w", err)
	}
	visit := func(track *models.Track) {
		if track.MbzID == nil || *track.MbzID == uuid.Nil {
			return
		}
		l.Debug().
			Str("title", track.Title).
			Str("mbz_id", track.MbzID.String()).
			Msg("BackfillTrackDurationsFromMusicBrainz: Backfilling duration from MusicBrainz")

		mbzTrack, err := mbzCaller.GetTrack(ctx, *track.MbzID)
		// A lookup ended by a shutdown is not a failure to report; one out of time is (#86).
		if errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		if err != nil {
			l.Err(err).
				Int32("track_id", track.ID).
				Msg("BackfillTrackDurationsFromMusicBrainz: Failed to fetch track from MusicBrainz")
			return
		}

		// Zero also covers a length that the catalog cannot store.
		durationSeconds := mbzTrack.DurationSeconds()
		if durationSeconds == 0 {
			l.Debug().
				Str("title", track.Title).
				Msg("BackfillTrackDurationsFromMusicBrainz: MusicBrainz track has no duration")
			return
		}

		err = store.UpdateTrack(ctx, db.UpdateTrackOpts{
			ID:       track.ID,
			Duration: durationSeconds,
		})
		if err != nil {
			l.Err(err).
				Int32("track_id", track.ID).
				Msg("BackfillTrackDurationsFromMusicBrainz: Failed to update track duration")
		} else {
			l.Info().
				Int32("track_id", track.ID).
				Int32("duration_seconds", durationSeconds).
				Msg("BackfillTrackDurationsFromMusicBrainz: Track duration backfilled successfully")
		}
	}
	attempted, cut, err := startupBackfill(ctx, start,
		func(from int32) ([]*models.Track, error) {
			l.Debug().Int32("ID", from).Msg("Fetching tracks to backfill from ID")
			return store.GetTracksWithNoDurationButHaveMbzID(ctx, from)
		},
		func(track *models.Track) int32 { return track.ID },
		visit,
	)
	switch {
	case err != nil:
		return fmt.Errorf("BackfillTrackDurationsFromMusicBrainz: failed to fetch tracks for duration backfill: %w", err)
	case cut:
		l.Info().
			Int("limit", startupBackfillLimit).
			Msg("BackfillTrackDurationsFromMusicBrainz: Stopped at the startup limit; remaining tracks wait for the next start")
	case attempted == 0:
		l.Info().Msg("BackfillTrackDurationsFromMusicBrainz: No tracks need updating. Skipping backfill...")
	default:
		l.Info().Msg("BackfillTrackDurationsFromMusicBrainz: Backfill complete")
	}
	return nil
}
