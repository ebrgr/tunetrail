package importer

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

type MalojaExportItem struct {
	Time  int64       `json:"time"`
	Track MalojaTrack `json:"track"`
}
type MalojaTrack struct {
	Artists []string `json:"artists"`
	Title   string   `json:"title"`
	Album   struct {
		Title string `json:"albumtitle"`
	} `json:"album"`
}

func (im *Importer) ImportMalojaFile(ctx context.Context, store importStore, mbzc mbz.MusicBrainzCaller, filename string) error {
	if db.ProfileID(ctx) <= 0 {
		return fmt.Errorf("explicit import profile required")
	}
	l := logger.FromContext(ctx)
	l.Info().Msgf("Beginning maloja import on file: %s", filename)
	file, err := os.Open(im.importPath(ctx, filename))
	if err != nil {
		l.Err(err).Msgf("Failed to read import file: %s", filename)
		return fmt.Errorf("ImportMalojaFile: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}
	// First pass: stream the whole file to validate it, so a refused file writes nothing,
	// exactly as when the file was decoded in memory (ISSUE-298).
	if err = streamMalojaJSON(ctx, file, func(*MalojaExportItem) error { return nil }); err != nil {
		countInvalidJSON(ctx, err)
		return fmt.Errorf("ImportMalojaFile: %w", err)
	}
	ctx, err = withFileIngest(ctx, store, db.ProfileID(ctx), "maloja", file)
	if err != nil {
		return err
	}
	if err = fileSizeUnchanged(file, info.Size()); err != nil {
		return fmt.Errorf("ImportMalojaFile: %w", err)
	}
	// Second pass: stream again and admit one scrobble at a time; seen() keeps the absolute ordinal.
	err = streamMalojaJSON(ctx, file, func(item *MalojaExportItem) error {
		seen(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		martists := make([]string, 0)
		// Maloja has a tendency to have the the artist order ['feature', 'main \u2022 feature'], so
		// here we try to turn that artist array into ['main', 'feature']
		item.Track.Artists = utils.MoveFirstMatchToFront(item.Track.Artists, " \u2022 ")
		for _, an := range item.Track.Artists {
			ans := strings.Split(an, " \u2022 ")
			martists = append(martists, ans...)
		}
		artists := utils.UniqueIgnoringCase(martists)
		if len(item.Track.Artists) < 1 || item.Track.Title == "" {
			l.Debug().Msg("Skipping invalid maloja import item")
			if len(item.Track.Artists) < 1 {
				ignored(ctx, reasonMissingArtist)
			} else {
				ignored(ctx, reasonMissingTitle)
			}
			return nil
		}
		ts := time.Unix(item.Time, 0)
		if !im.inImportTimeWindow(ts) {
			l.Debug().Msgf("Skipping import due to import time rules")
			ignored(ctx, reasonOutsideWindow)
			return nil
		}
		opts := catalog.SubmitListenOpts{
			MbzCaller:      mbzc,
			Artist:         item.Track.Artists[0],
			ArtistNames:    artists,
			TrackTitle:     item.Track.Title,
			ReleaseTitle:   item.Track.Album.Title,
			Time:           ts.Local(),
			Client:         "maloja",
			ProfileID:      db.ProfileID(ctx),
			SkipCacheImage: true, // Part of the receipt digest; no image search reads it (#155).
		}
		if err := submitFileListen(ctx, opts, ""); err != nil {
			l.Err(err).Msg("Failed to import maloja playback item")
			return fmt.Errorf("ImportMalojaFile: %w", err)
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
