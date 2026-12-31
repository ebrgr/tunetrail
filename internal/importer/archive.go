package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

// ArchiveRestorer saves one page of a TuneTrail archive in a transaction. Like FeedbackRestorer and
// PackageImageStore, it stays out of Store because only archives need it; an archive is refused
// when it is missing. The production store must have the three, and the engine checks that at
// build time (#106).
type ArchiveRestorer interface {
	RestoreArchive(context.Context, int32, []*db.ExportItem) (int, error)
}

// FeedbackRestorer saves the favorites of a version 4 archive.
type FeedbackRestorer interface {
	SetRecordingFeedback(context.Context, db.RecordingFeedback, bool) error
}

// archiveRestorePageSize bounds the listens one restore transaction receives,
// so import memory stays proportional to a page rather than the archive size
// (ISSUE-245).
const archiveRestorePageSize = 25000

// validateArchiveListen checks one archive listen before anything is written:
// the first streamed pass rejects the file without saving a prefix (ISSUE-245).
func validateArchiveListen(l *export.KoitoListen) error {
	id := l.Identity
	var releaseID int32
	if id != nil && id.ReleaseID != nil {
		releaseID = *id.ReleaseID
	}
	// Validate the optional playback measurement before restoring the archive.
	if id == nil || id.EventID == "" || id.EventNamespace == "" || id.CatalogNamespace == "" ||
		id.OccurrenceID <= 0 || id.RecordingID <= 0 || releaseID < 0 || id.Origin == "" ||
		len(id.Provenance) == 0 || id.Provenance[0] != '[' || !json.Valid(id.Provenance) || l.ListenedAt.IsZero() ||
		(l.DurationPlayed != nil && (*l.DurationPlayed < 0 || *l.DurationPlayed > math.MaxInt32)) ||
		l.Track.Duration < 0 || l.Track.Duration > math.MaxInt32 || l.Track.DiscNumber < 0 || l.Track.TrackNumber < 0 ||
		getPrimaryAliasFromAliasSlice(l.Track.Aliases) == "" ||
		(releaseID > 0 && getPrimaryAliasFromAliasSlice(l.Album.Aliases) == "") {
		return invalidFile(fmt.Errorf("invalid TuneTrail archive item"))
	}
	if l.Track.MBIDSource != "" && l.Track.MBIDSource != "validated" && l.Track.MBIDSource != "legacy_declared" {
		source, at := ingest.DeclaredMBIDProvenance(l.Track.MBIDSource, l.Track.MBIDDeclaredAt)
		if source == "" || at == "" || l.Track.MBID == nil {
			return invalidFile(fmt.Errorf("invalid recording MBID provenance"))
		}
	}
	for _, declaration := range l.Track.MBIDDeclarations {
		source, at := ingest.DeclaredMBIDProvenance(declaration.Source, declaration.DeclaredAt)
		if source == "" || at == "" || declaration.MBID == uuid.Nil || len(declaration.Instance) > 1024 {
			return invalidFile(fmt.Errorf("invalid recording MBID declaration"))
		}
	}
	if err := validateArchiveMetadata(l); err != nil {
		return err
	}
	if _, err := archiveCredits(l.Artists, releaseID > 0); err != nil {
		return err
	}
	_, err := archiveCredits(l.Album.Artists, true)
	return err
}

// Descriptive kinds each archive entity may carry, matching the database constraints (ISSUE-103).
var (
	trackMetadataKinds   = []string{"genre", "tag", "recording_year", "isrc", "bpm", "first_recording_date"}
	releaseMetadataKinds = []string{"genre", "tag", "release_date", "first_release_date"}
	artistMetadataKinds  = []string{"genre", "tag", "artist_origin_country"}
	metadataSourceName   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// maxArchiveMetadata bounds the values of one entity; the stream reader already bounds each string,
// and no tighter length applies, so an exported value is always accepted back.
const maxArchiveMetadata = 512

// validateArchiveMetadata rejects values the destination could not store, before anything is written.
func validateArchiveMetadata(l *export.KoitoListen) error {
	check := func(values []models.DescriptiveObservation, kinds []string) error {
		if len(values) > maxArchiveMetadata {
			return invalidFile(fmt.Errorf("too much archive metadata"))
		}
		for _, v := range values {
			if !slices.Contains(kinds, v.Kind) || strings.TrimSpace(v.Value) == "" ||
				!metadataSourceName.MatchString(v.Source) {
				return invalidFile(fmt.Errorf("invalid archive metadata"))
			}
			if _, err := time.Parse(time.RFC3339Nano, v.ObservedAt); err != nil {
				return invalidFile(fmt.Errorf("invalid archive metadata time"))
			}
		}
		return nil
	}
	if err := check(l.Track.Metadata, trackMetadataKinds); err != nil {
		return err
	}
	if err := check(l.Album.Metadata, releaseMetadataKinds); err != nil {
		return err
	}
	for _, artist := range l.Artists {
		if err := check(artist.Metadata, artistMetadataKinds); err != nil {
			return err
		}
	}
	return nil
}

// archiveExportItem validates one streamed archive listen and converts it to
// the restore item (ISSUE-245).
func archiveExportItem(l *export.KoitoListen) (*db.ExportItem, error) {
	if err := validateArchiveListen(l); err != nil {
		return nil, err
	}
	id := l.Identity
	var releaseID int32
	if id != nil && id.ReleaseID != nil {
		releaseID = *id.ReleaseID
	}
	item := &db.ExportItem{
		EventID: id.EventID, EventNamespace: id.EventNamespace, CatalogNamespace: id.CatalogNamespace,
		TrackID: id.OccurrenceID, RecordingID: id.RecordingID, ReleaseID: releaseID,
		Origin: id.Origin, Provenance: id.Provenance, ListenedAt: l.ListenedAt, Client: &l.Client,
		TrackMbid: l.Track.MBID, TrackReference: l.Track.TrackMBID, DiscNumber: l.Track.DiscNumber,
		TrackNumber: l.Track.TrackNumber, MBIDSource: l.Track.MBIDSource,
		MBIDDeclaredAt:        l.Track.MBIDDeclaredAt,
		RecordingDeclarations: l.Track.MBIDDeclarations,
		DurationPlayed:        l.DurationPlayed, TrackDuration: int32(l.Track.Duration), TrackAliases: l.Track.Aliases, //nolint:gosec // validateArchiveListen bounds the duration to 32 bits
		ReleaseMbid: l.Album.MBID, VariousArtists: l.Album.VariousArtists, ReleaseAliases: l.Album.Aliases,
		ReleaseImageSource: imagefetch.PublicSource(l.Album.ImageUrl),
		TrackMetadata:      l.Track.Metadata, ReleaseMetadata: l.Album.Metadata,
	}
	// The validation pass above already accepted these credits.
	item.Artists, _ = archiveCredits(l.Artists, releaseID > 0)
	item.ReleaseArtists, _ = archiveCredits(l.Album.Artists, true)
	return item, nil
}

// restoreArchivePage commits one validated page in an atomic restore and
// reports how many of its listens were saved (ISSUE-245).
func restoreArchivePage(ctx context.Context, store importStore, profileID int32, items []*db.ExportItem) (int, error) {
	restorer, ok := store.(ArchiveRestorer)
	if !ok {
		return 0, fmt.Errorf("archive restore is unavailable")
	}
	count, err := restorer.RestoreArchive(ctx, profileID, items)
	if err != nil {
		return 0, fmt.Errorf("restore TuneTrail archive: %w", err)
	}
	return count, nil
}

// archiveCredits validates visible names while preserving separate artist identities.
func archiveCredits(artists []export.KoitoArtist, identified bool) ([]models.ArtistWithFullAliases, error) {
	var credits []models.ArtistWithFullAliases
	for _, a := range artists {
		name := getPrimaryAliasFromAliasSlice(a.Aliases)
		if name == "" || (identified && a.ID <= 0) {
			return nil, invalidFile(fmt.Errorf("invalid TuneTrail archive artist"))
		}
		source, at := ingest.DeclaredMBIDProvenance(a.MBIDSource, a.MBIDDeclaredAt)
		if (a.MBIDSource != "" && (source == "" || at == "" || a.MBID == nil)) || (a.MBIDSource == "" && a.MBIDDeclaredAt != "") {
			return nil, invalidFile(fmt.Errorf("invalid artist MBID provenance"))
		}
		for _, declaration := range a.MBIDDeclarations {
			source, at := ingest.DeclaredMBIDProvenance(declaration.Source, declaration.DeclaredAt)
			if source == "" || at == "" || declaration.MBID == uuid.Nil || len(declaration.Instance) > 1024 {
				return nil, invalidFile(fmt.Errorf("invalid artist MBID declaration"))
			}
		}
		credits = append(credits, models.ArtistWithFullAliases{
			ID: a.ID, Name: name, MbzID: a.MBID, Aliases: a.Aliases, IsPrimary: a.IsPrimary,
			MBIDSource: source, MBIDDeclaredAt: at,
			MBIDDeclarations: a.MBIDDeclarations,
			ImageSource:      imagefetch.PublicSource(a.ImageUrl),
			Metadata:         a.Metadata,
		})
	}
	return credits, nil
}
