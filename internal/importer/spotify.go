package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/logger"
	mbz "github.com/ebrgr/tunetrail/internal/mbz"
)

type SpotifyExportItem struct {
	rawTimestamp string
	Timestamp    time.Time `json:"ts"`
	TrackName    string    `json:"master_metadata_track_name"`
	ArtistName   string    `json:"master_metadata_album_artist_name"`
	AlbumName    string    `json:"master_metadata_album_album_name"`
	ReasonEnd    string    `json:"reason_end"`
	MsPlayed     *int32    `json:"ms_played"`
}

// UnmarshalJSON captures the source timestamp before time.Time normalizes its spelling.
func (item *SpotifyExportItem) UnmarshalJSON(data []byte) error {
	type row SpotifyExportItem
	var observed struct {
		*row
		Timestamp string `json:"ts"`
	}
	observed.row = (*row)(item)
	if err := json.Unmarshal(data, &observed); err != nil {
		return err
	}
	item.rawTimestamp = observed.Timestamp
	if observed.Timestamp == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, observed.Timestamp)
	item.Timestamp = at
	return err
}

func (im *Importer) ImportSpotifyFile(ctx context.Context, store importStore, mbzc mbz.MusicBrainzCaller, filename string) error {
	if db.ProfileID(ctx) <= 0 {
		return fmt.Errorf("explicit import profile required")
	}
	l := logger.FromContext(ctx)
	l.Info().Msgf("Beginning spotify import on file: %s", filename)
	file, err := os.Open(im.importPath(ctx, filename))
	if err != nil {
		l.Err(err).Msgf("Failed to read import file: %s", filename)
		return fmt.Errorf("ImportSpotifyFile: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}
	// First pass: stream the whole file to validate it, so a refused file writes nothing,
	// exactly as when the file was decoded in memory (ISSUE-298).
	if err = streamSpotifyJSON(ctx, file, func(*SpotifyExportItem) error { return nil }); err != nil {
		countInvalidJSON(ctx, err)
		return fmt.Errorf("ImportSpotifyFile: %w", err)
	}
	ctx, err = withFileIngest(ctx, store, db.ProfileID(ctx), "spotify", file)
	if err != nil {
		return err
	}
	if err = fileSizeUnchanged(file, info.Size()); err != nil {
		return fmt.Errorf("ImportSpotifyFile: %w", err)
	}
	// Second pass: stream again and admit one item at a time; seen() keeps the absolute ordinal.
	err = streamSpotifyJSON(ctx, file, func(item *SpotifyExportItem) error {
		seen(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		if item.ReasonEnd != "trackdone" {
			ignored(ctx, reasonNotTrackDone)
			return nil
		}
		if !im.inImportTimeWindow(item.Timestamp) {
			l.Debug().Msgf("Skipping import due to import time rules")
			ignored(ctx, reasonOutsideWindow)
			return nil
		}
		if item.TrackName == "" || item.ArtistName == "" {
			l.Debug().Msg("Skipping non-track item")
			if item.ArtistName == "" {
				ignored(ctx, reasonMissingArtist)
			} else {
				ignored(ctx, reasonMissingTitle)
			}
			return nil
		}
		opts := catalog.SubmitListenOpts{
			MbzCaller:      mbzc,
			Artist:         item.ArtistName,
			TrackTitle:     item.TrackName,
			ReleaseTitle:   item.AlbumName,
			Time:           item.Timestamp,
			Client:         "spotify",
			ProfileID:      db.ProfileID(ctx),
			SkipCacheImage: true, // Part of the receipt digest; no image search reads it (#155).
		}
		err := submitFileListen(ctx, opts, item.Timestamp.Format(time.RFC3339Nano), func(snapshot *ingest.Snapshot) {
			snapshot.ArtistNames = []string{item.ArtistName}
			snapshot.OriginalTime = item.rawTimestamp
			// Keep the completed-play duration as the legacy catalog estimate.
			if item.MsPlayed != nil {
				// A time below zero is unknown, like a missing one (#91).
				snapshot.DurationMS = int64(max(*item.MsPlayed, 0))
				snapshot.DurationPlayed = ingest.PlayedSeconds(float64(*item.MsPlayed) / 1000)
			}
			snapshot.TimeSemantics = "end"
		})
		if err != nil {
			l.Err(err).Msg("Failed to import spotify playback item")
			return fmt.Errorf("ImportSpotifyFile: %w", err)
		}
		return im.throttle(ctx)
	})
	if err != nil {
		return err
	}
	if err := flushFileIngest(ctx); err != nil {
		return err
	}
	if err := failIfNothingAdmitted(ctx, filename); err != nil {
		return err
	}
	return im.finishImport(ctx, filename, admittedCount(ctx))
}
