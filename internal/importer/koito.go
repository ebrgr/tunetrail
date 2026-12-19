package importer

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

// ImportKoitoFile preserves owner-import provenance through catalog writes and image downloads.
func ImportKoitoFile(ctx context.Context, store importStore, filename string) error {
	if db.ProfileID(ctx) <= 0 {
		return fmt.Errorf("explicit import profile required")
	}
	profileID := db.ProfileID(ctx)
	ctx = db.WithoutProfile(ctx)
	if untrustedImport(ctx) {
		ctx = db.WithImportedCatalog(ctx, profileID)
	}
	l := logger.FromContext(ctx)
	l.Info().Msgf("Beginning TuneTrail/Koito import on file: %s", filename) // same JSON schema (ISSUE-111)
	f, err := os.Open(importPath(ctx, filename))
	if err != nil {
		return fmt.Errorf("ImportKoitoFile: os.Open: %w", err)
	}
	defer f.Close()

	// A package is the same history in a zip with its covers; it is accepted only from the server's
	// import folder (ISSUE-103).
	zipped, err := isZip(f)
	if err != nil {
		return fmt.Errorf("ImportKoitoFile: %w", err)
	}
	var version string
	var saved, present int
	if zipped && !folderImport(ctx) {
		return fmt.Errorf("%w: %w", ErrInvalidFile, ErrPackageUpload)
	}
	if zipped {
		saved, present, err = importPackage(ctx, store, profileID, f)
		version = export.ArchiveVersion
	} else {
		version, saved, present, err = restoreKoitoHistory(ctx, store, profileID, f, nil)
	}
	if err != nil {
		return fmt.Errorf("ImportKoitoFile: %w", err)
	}
	if export.IsArchive(version) {
		// Folder and API imports have no result screen: the log reports what was recognized (ISSUE-252).
		l.Info().Int("saved", saved).Int("already_present", present).Msg("TuneTrail archive restored")
	}
	// Active imports admit receipts instead of saving listens directly.
	if n := admittedCount(ctx); n > saved {
		saved = n
	}
	return finishImport(ctx, filename, saved)
}

// restoreKoitoHistory validates and saves one JSON history, returning its version and the listens
// saved and already present. cite, set by package restores, sees every listen that is restored and
// requires an archive version, which is checked before anything is written.
func restoreKoitoHistory(ctx context.Context, store importStore, profileID int32, f *os.File, cite func(*db.ExportItem)) (version string, saved, present int, err error) {
	l := logger.FromContext(ctx)
	// First pass: stream the export once to validate every listen before
	// anything is written, so a rejected archive saves nothing, exactly as
	// before the streaming change (ISSUE-245).
	// Versions 2 and 3 share the archive path; 3 only adds optional metadata (ISSUE-103).
	_, err = streamKoitoJSON(ctx, f, func(version string, _ int, listen *export.KoitoListen) error {
		if cite != nil && !export.IsArchive(version) {
			return invalidFile(fmt.Errorf("a package requires an archive history"))
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		switch {
		case export.IsArchive(version):
			return validateArchiveListen(listen)
		case version == "1":
			return validateLegacyListen(listen)
		default:
			return invalidFile(fmt.Errorf("unsupported TuneTrail/Koito export version"))
		}
	})
	if err != nil {
		return "", 0, 0, fmt.Errorf("Decode: %w", err)
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return "", 0, 0, err
	}

	// Second pass: stream again and ingest. Version 2 listens restore in
	// bounded pages, so import memory stays proportional to one page instead of
	// the archive; version 1 listens pass through the existing bounded file
	// ingest pages.
	var page []*db.ExportItem
	var ingestCtx context.Context
	restorePage := func() error {
		count, err := restoreArchivePage(ctx, store, profileID, page)
		if err != nil {
			return err
		}
		saved += count
		present += len(page) - count
		page = page[:0]
		return nil
	}
	version, err = streamKoitoJSON(ctx, f, func(version string, _ int, listen *export.KoitoListen) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch {
		case export.IsArchive(version):
			item, err := archiveExportItem(listen)
			if err != nil {
				return err
			}
			// Keep the pre-streaming order: validation first, then the file
			// ordinal, then the import time window.
			seen(ctx)
			if !inImportTimeWindow(listen.ListenedAt) {
				ignored(ctx, reasonOutsideWindow)
				return nil
			}
			if cite != nil {
				cite(item)
			}
			page = append(page, item)
			if len(page) == archiveRestorePageSize {
				return restorePage()
			}
			return nil
		case version == "1":
			if ingestCtx == nil {
				ingestCtx, err = withFileIngest(ctx, store, profileID, "koito", f)
				if err != nil {
					return err
				}
				l.Info().Msg("Beginning TuneTrail/Koito data import")
			}
			return ingestLegacyListen(ingestCtx, listen)
		default:
			return invalidFile(fmt.Errorf("unsupported TuneTrail/Koito export version"))
		}
	}, func(f db.RecordingFeedback) error {
		fs, ok := store.(interface {
			SetRecordingFeedback(context.Context, db.RecordingFeedback, bool) error
		})
		if !ok {
			return fmt.Errorf("feedback restore unavailable")
		}
		return fs.SetRecordingFeedback(db.WithProfile(ctx, profileID), f, true)
	})
	if err != nil {
		return "", 0, 0, fmt.Errorf("Decode: %w", err)
	}
	switch {
	case export.IsArchive(version):
		if len(page) != 0 {
			if err := restorePage(); err != nil {
				return "", 0, 0, err
			}
		}
	case version == "1":
		if ingestCtx != nil {
			if err := flushFileIngest(ingestCtx); err != nil {
				return "", 0, 0, err
			}
		}
	default:
		return "", 0, 0, invalidFile(fmt.Errorf("unsupported TuneTrail/Koito export version"))
	}
	return version, saved, present, nil
}

// validateLegacyListen checks the required identities of one version 1 listen
// during the first streaming pass, before anything is written (ISSUE-245).
func validateLegacyListen(item *export.KoitoListen) error {
	if item.Track.Duration < 0 || item.Track.Duration > math.MaxInt32 ||
		(item.DurationPlayed != nil && (*item.DurationPlayed < 0 || *item.DurationPlayed > math.MaxInt32)) {
		return invalidFile(fmt.Errorf("invalid track duration"))
	}
	// Uploaded exports are untrusted and an empty artist list must not panic at artistIds[0].
	if len(item.Artists) == 0 || getPrimaryAliasFromAliasSlice(item.Track.Aliases) == "" {
		return invalidFile(fmt.Errorf("invalid TuneTrail/Koito export: artists and track required"))
	}
	for _, artist := range item.Artists {
		if getPrimaryAliasFromAliasSlice(artist.Aliases) == "" {
			return invalidFile(fmt.Errorf("invalid TuneTrail/Koito export: artist name required"))
		}
	}
	return nil
}

// ingestLegacyListen validates one version 1 listen and admits it through the
// bounded file shadow page; the streamed reader feeds it in order (ISSUE-245).
func ingestLegacyListen(ctx context.Context, item *export.KoitoListen) error {
	if err := validateLegacyListen(item); err != nil {
		return err
	}
	seen(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if !inImportTimeWindow(item.ListenedAt) {
		logger.FromContext(ctx).Debug().Msgf("Skipping import due to import time rules")
		ignored(ctx, reasonOutsideWindow)
		return nil
	}
	snapshot := ingest.Snapshot{
		Artist:  getPrimaryAliasFromAliasSlice(item.Artists[0].Aliases),
		Title:   getPrimaryAliasFromAliasSlice(item.Track.Aliases),
		Release: getPrimaryAliasFromAliasSlice(item.Album.Aliases),
		// Preserve optional playback time in legacy-format imports too.
		DurationPlayed: item.DurationPlayed,
		DurationMS:     int64(item.Track.Duration) * 1000,
		Client:         item.Client,
		OriginalTime:   item.ListenedAt.Format(time.RFC3339Nano),
	}
	// Admit the observed native item before resolving or mutating catalog metadata.
	snapshot.OriginalTime = item.OriginalListenedAt
	snapshot.OwnerImport = untrustedImport(ctx)
	snapshot.NativeVariousArtists = item.Album.VariousArtists
	snapshot.NativeReleaseImage = imagefetch.PublicSource(item.Album.ImageUrl)
	snapshot.TrackMBID = item.Track.TrackMBID
	snapshot.DiscNumber, snapshot.TrackNumber = item.Track.DiscNumber, item.Track.TrackNumber
	snapshot.MBIDSource, snapshot.MBIDDeclaredAt = ingest.DeclaredMBIDProvenance(item.Track.MBIDSource, item.Track.MBIDDeclaredAt)
	if item.Track.MBID != nil && *item.Track.MBID != uuid.Nil {
		snapshot.Recording = item.Track.MBID.String()
	}
	if item.Album.MBID != nil && *item.Album.MBID != uuid.Nil {
		snapshot.ReleaseMBID = item.Album.MBID.String()
	}
	for _, artist := range item.Artists {
		name := getPrimaryAliasFromAliasSlice(artist.Aliases)
		snapshot.ArtistNames = append(snapshot.ArtistNames, name)
		if source := imagefetch.PublicSource(artist.ImageUrl); source != "" {
			if snapshot.NativeArtistImages == nil {
				snapshot.NativeArtistImages = make(map[string]string)
			}
			snapshot.NativeArtistImages[name] = source
		}
		if artist.MBID != nil && *artist.MBID != uuid.Nil {
			snapshot.ArtistMbidMappings = append(snapshot.ArtistMbidMappings, ingest.ArtistMapping{Name: name, MBID: artist.MBID.String()})
		}
	}
	return captureFileListen(ctx, snapshot, item.ListenedAt, *item)
}
func getPrimaryAliasFromAliasSlice(aliases []models.Alias) string {
	for _, a := range aliases {
		if a.Primary {
			return a.Alias
		}
	}
	return ""
}

// budgetNativeAliases keeps the longest prefix that fits with the required snapshot fields.
func budgetNativeAliases(snapshot ingest.Snapshot, item export.KoitoListen) ingest.Snapshot {
	type entry struct{ field, artist, name string }
	var entries []entry
	add := func(field, artist string, aliases []models.Alias) {
		for _, alias := range aliases {
			if name := strings.TrimSpace(alias.Alias); !alias.Primary && name != "" {
				entries = append(entries, entry{field, artist, name})
			}
		}
	}
	seen := make(map[string]bool)
	for _, field := range item.AliasFieldOrder {
		if seen[field] {
			continue
		}
		seen[field] = true
		switch field {
		case "track":
			add(field, "", item.Track.Aliases)
		case "album":
			add(field, "", item.Album.Aliases)
		case "artists":
			for _, artist := range item.Artists {
				add(field, getPrimaryAliasFromAliasSlice(artist.Aliases), artist.Aliases)
			}
		}
	}
	if len(entries) == 0 {
		return snapshot
	}
	build := func(n int) ingest.Snapshot {
		bounded := snapshot
		bounded.IgnoredAliasLimit = len(entries) - n
		if n == 0 {
			return bounded
		}
		aliases := &ingest.NativeAliases{Artists: make(map[string][]string)}
		for _, alias := range entries[:n] {
			switch alias.field {
			case "track":
				aliases.Track = append(aliases.Track, alias.name)
			case "album":
				aliases.Release = append(aliases.Release, alias.name)
			case "artists":
				aliases.Artists[alias.artist] = append(aliases.Artists[alias.artist], alias.name)
			}
		}
		bounded.NativeAliases = aliases
		return bounded
	}
	// No encoded alias uses fewer than three bytes including JSON delimiters.
	upper := min(len(entries), ingest.MaxItemBytes/3)
	firstTooLarge := sort.Search(upper+1, func(n int) bool {
		encoded, _ := (ingest.Item{Snapshot: build(n), ListenedAt: item.ListenedAt}).Encode()
		return len(encoded) > ingest.MaxItemBytes
	})
	return build(max(0, firstTooLarge-1))
}
