package export

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imagefetch"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

type KoitoExport struct {
	Version    string                 `json:"version"`
	ExportedAt time.Time              `json:"exported_at"` // RFC3339
	User       string                 `json:"user"`        // username
	Listens    []KoitoListen          `json:"listens"`
	Favorites  []db.RecordingFeedback `json:"favorites,omitempty"`
}

// ArchiveVersion adds optional portable feedback; future optional sections need no version bump.
const ArchiveVersion = "4"

// IsArchive reports the versions that carry stable identities and restore through the archive path.
func IsArchive(version string) bool {
	return version == "2" || version == "3" || version == ArchiveVersion
}

// IsSupported reports the versions that can be exported and imported.
func IsSupported(version string) bool { return version == "1" || IsArchive(version) }

type ArchiveIdentity struct {
	EventID          string          `json:"event_id"`
	EventNamespace   string          `json:"event_namespace"`
	CatalogNamespace string          `json:"catalog_namespace"`
	OccurrenceID     int32           `json:"occurrence_id"`
	RecordingID      int64           `json:"recording_id"`
	ReleaseID        *int32          `json:"release_id"`
	Origin           string          `json:"origin"`
	Provenance       json.RawMessage `json:"provenance"`
}

type KoitoListen struct {
	AliasFieldOrder    []string         `json:"-"`
	Identity           *ArchiveIdentity `json:"identity,omitempty"`
	OriginalListenedAt string           `json:"-"`
	ListenedAt         time.Time        `json:"listened_at"`
	DurationPlayed     *int64           `json:"duration_played,omitempty"`
	Client             string           `json:"client"`
	Track              KoitoTrack       `json:"track"`
	Album              KoitoAlbum       `json:"album"`
	Artists            []KoitoArtist    `json:"artists"`
}

// UnmarshalJSON retains the original timestamp for occurrence import receipts.
func (item *KoitoListen) UnmarshalJSON(data []byte) error {
	type listen KoitoListen
	var value struct {
		*listen
		Time string `json:"listened_at"`
	}
	value.listen = (*listen)(item)
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	// Keep the order of alias-bearing fields for the bounded v1 import snapshot.
	fields := json.NewDecoder(bytes.NewReader(data))
	if _, err := fields.Token(); err != nil {
		return err
	}
	for fields.More() {
		token, err := fields.Token()
		if err != nil {
			return err
		}
		key, _ := token.(string)
		switch key {
		case "track", "album", "artists":
			item.AliasFieldOrder = append(item.AliasFieldOrder, key)
		}
		var ignored json.RawMessage
		if err := fields.Decode(&ignored); err != nil {
			return err
		}
	}
	item.OriginalListenedAt = value.Time
	if value.Time == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, value.Time)
	item.ListenedAt = at
	return err
}

type KoitoTrack struct {
	TrackMBID        string                          `json:"track_mbid,omitempty"`
	DiscNumber       int                             `json:"disc_number,omitempty"`
	TrackNumber      int                             `json:"track_number,omitempty"`
	MBIDSource       string                          `json:"mbid_source,omitempty"`
	MBIDDeclaredAt   string                          `json:"mbid_declared_at,omitempty"`
	MBIDDeclarations []models.MBIDDeclaration        `json:"mbid_declarations,omitempty"`
	MBID             *uuid.UUID                      `json:"mbid"`
	Duration         int                             `json:"duration"`
	Aliases          []models.Alias                  `json:"aliases"`
	Metadata         []models.DescriptiveObservation `json:"metadata,omitempty"`
}
type KoitoAlbum struct {
	Artists        []KoitoArtist                   `json:"artists,omitempty"`
	ImageUrl       string                          `json:"image_url"`
	MBID           *uuid.UUID                      `json:"mbid"`
	Aliases        []models.Alias                  `json:"aliases"`
	VariousArtists bool                            `json:"various_artists"`
	Metadata       []models.DescriptiveObservation `json:"metadata,omitempty"`
}
type KoitoArtist struct {
	ID               int32                           `json:"id,omitempty"`
	ImageUrl         string                          `json:"image_url"`
	MBID             *uuid.UUID                      `json:"mbid"`
	MBIDSource       string                          `json:"mbid_source,omitempty"`
	MBIDDeclaredAt   string                          `json:"mbid_declared_at,omitempty"`
	MBIDDeclarations []models.MBIDDeclaration        `json:"mbid_declarations,omitempty"`
	IsPrimary        bool                            `json:"is_primary"`
	Aliases          []models.Alias                  `json:"aliases"`
	Metadata         []models.DescriptiveObservation `json:"metadata,omitempty"`
}

// checkedWriter converts malformed short writes into an observable stream error.
type checkedWriter struct{ io.Writer }

func (w checkedWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}

// ExportData writes the current TuneTrail archive.
func ExportData(ctx context.Context, profile *models.ListeningProfile, store db.ExportStore, out io.Writer) error {
	return ExportVersion(ctx, profile, store, out, ArchiveVersion)
}

// ExportVersion writes the selected wire format using the same event cursor.
func ExportVersion(ctx context.Context, profile *models.ListeningProfile, store db.ExportStore, out io.Writer, version string) error {
	if !IsSupported(version) {
		return db.ErrInvalidInput
	}
	out = checkedWriter{out}
	var cursor string
	var ceiling int64
	pageSize := int32(1000)

	l := logger.FromContext(ctx)
	// Version 2 adds native identities while retaining the Koito presentation fields.
	l.Info().Msg("ExportData: generating TuneTrail archive")
	exportedAt := time.Now()

	encodedName, err := json.Marshal(profile.DisplayName)
	if err != nil {
		return err
	}
	// Write the opening of the JSON manually
	_, err = fmt.Fprintf(out, "{\n  \"version\": \""+version+"\",\n  \"exported_at\": \"%s\",\n  \"user\": %s,\n  \"listens\": [\n", exportedAt.UTC().Format(time.RFC3339), encodedName)
	if err != nil {
		return fmt.Errorf("ExportData: %w", err)
	}

	first := true
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := store.GetExportPage(ctx, db.GetExportPageOpts{
			ProfileID:       profile.ID,
			AfterEventID:    cursor,
			ThroughSequence: ceiling,
			Limit:           pageSize,
		})
		if err != nil {
			return fmt.Errorf("ExportData: %w", err)
		}
		if len(rows) == 0 {
			break
		}

		// Both wire versions reuse the first page's insertion ceiling.
		ceiling = rows[0].ThroughSequence
		for _, r := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			cursor = r.Cursor
			// The legacy format requires an album and has no event identity fields.
			if version == "1" && r.ReleaseID == 0 {
				continue
			}
			// Adds a comma after each listen item
			if !first {
				if _, err := io.WriteString(out, ",\n"); err != nil {
					return fmt.Errorf("ExportData: %w", err)
				}
			}
			first = false

			exported := convertToExportFormat(r)
			// Older versions keep their published shape, without descriptive metadata.
			if version == "1" || version == "2" {
				exported.Track.Metadata, exported.Album.Metadata = nil, nil
				for i := range exported.Artists {
					exported.Artists[i].Metadata = nil
				}
			}
			if version == "1" {
				exported.Identity = nil
				exported.Album.Artists = nil
				// Version 1 cannot retain external provenance and must not turn claims into global IDs.
				if exported.Track.MBIDSource == "navidrome-subsonic" || exported.Track.MBIDSource == "listenbrainz-lookup" || exported.Track.MBIDSource == "source-event" {
					exported.Track.MBID = nil
				}
				exported.Track.MBIDDeclarations = nil
				exported.Track.TrackMBID = ""
				exported.Track.DiscNumber, exported.Track.TrackNumber = 0, 0
				exported.Track.MBIDSource = ""
				exported.Track.MBIDDeclaredAt = ""
				for i := range exported.Artists {
					exported.Artists[i].ID = 0
					if exported.Artists[i].MBIDSource != "" {
						exported.Artists[i].MBID = nil
					}
					exported.Artists[i].MBIDSource = ""
					exported.Artists[i].MBIDDeclaredAt = ""
					exported.Artists[i].MBIDDeclarations = nil
				}
			}

			raw, err := json.MarshalIndent(exported, "    ", "  ")

			// needed to make the listen item start at the right indent level
			if _, err := io.WriteString(out, "    "); err != nil {
				return fmt.Errorf("ExportData: %w", err)
			}

			if err != nil {
				return fmt.Errorf("ExportData: marshal: %w", err)
			}
			if _, err := out.Write(raw); err != nil {
				return fmt.Errorf("ExportData: %w", err)
			}
		}
	}

	// Version 4 carries preferences even when the profile has no listens.
	if version == ArchiveVersion {
		favorites, err := store.RecordingFeedback(db.WithProfile(ctx, profile.ID))
		if err != nil {
			return err
		}
		if _, err = io.WriteString(out, "\n  ],\n  \"favorites\": "); err != nil {
			return err
		}
		if err = json.NewEncoder(out).Encode(favorites); err != nil {
			return err
		}
		_, err = io.WriteString(out, "}\n")
		return err
	}
	// Write closing of the JSON array and object
	_, err = out.Write([]byte("\n  ]\n}\n"))
	if err != nil {
		return fmt.Errorf("ExportData: f.Write: %w", err)
	}

	l.Info().Msgf("Export successfully created")
	return nil
}

// convertToExportFormat carries scoped recording declarations into the archive.
func convertToExportFormat(item *db.ExportItem) *KoitoListen {
	var client string
	if item.Client != nil {
		client = *item.Client
	}
	ret := &KoitoListen{
		Identity: &ArchiveIdentity{
			EventID: item.EventID, EventNamespace: item.EventNamespace, CatalogNamespace: item.CatalogNamespace,
			OccurrenceID: item.TrackID, RecordingID: item.RecordingID, Origin: item.Origin,
			Provenance: item.Provenance,
		},
		// A missing value stays absent in archives for compatibility with older exports.
		ListenedAt: item.ListenedAt.UTC(), DurationPlayed: item.DurationPlayed,
		Track: KoitoTrack{
			MBID:      item.TrackMbid,
			TrackMBID: item.TrackReference, DiscNumber: item.DiscNumber, TrackNumber: item.TrackNumber, MBIDSource: item.MBIDSource, MBIDDeclaredAt: item.MBIDDeclaredAt, MBIDDeclarations: item.RecordingDeclarations,
			Duration: int(item.TrackDuration),
			Aliases:  item.TrackAliases,
			Metadata: item.TrackMetadata,
		},
		Client: client,
		Album: KoitoAlbum{
			MBID:           item.ReleaseMbid,
			ImageUrl:       imagefetch.Shareable(item.ReleaseImageSource),
			VariousArtists: item.VariousArtists,
			Aliases:        item.ReleaseAliases,
			Metadata:       item.ReleaseMetadata,
		},
	}
	// Scoped recording IDs remain declarations for archive readers that ignore new fields.
	if ret.Track.MBIDSource == "navidrome-subsonic" || ret.Track.MBIDSource == "listenbrainz-lookup" || ret.Track.MBIDSource == "source-event" {
		found := false
		if ret.Track.MBID != nil {
			for _, d := range ret.Track.MBIDDeclarations {
				if d.MBID == *ret.Track.MBID && d.Source == ret.Track.MBIDSource && d.DeclaredAt == ret.Track.MBIDDeclaredAt {
					found = true
					break
				}
			}
		}
		if !found && ret.Track.MBID != nil {
			ret.Track.MBIDDeclarations = append(append([]models.MBIDDeclaration(nil), ret.Track.MBIDDeclarations...), models.MBIDDeclaration{MBID: *ret.Track.MBID, Source: ret.Track.MBIDSource, DeclaredAt: ret.Track.MBIDDeclaredAt, Instance: "selected"})
		}
		ret.Track.MBID = nil
		ret.Track.MBIDSource = ""
		ret.Track.MBIDDeclaredAt = ""
	}
	if item.ReleaseID != 0 {
		ret.Identity.ReleaseID = &item.ReleaseID
	}
	ret.Artists = exportCredits(item.Artists)
	ret.Album.Artists = exportCredits(item.ReleaseArtists)
	return ret
}

// exportCredits serializes album and occurrence credits with independent roles.
func exportCredits(artists []models.ArtistWithFullAliases) []KoitoArtist {
	var credits []KoitoArtist
	for _, artist := range artists {
		credit := KoitoArtist{
			ID: artist.ID, IsPrimary: artist.IsPrimary, MBID: artist.MbzID, MBIDSource: artist.MBIDSource, MBIDDeclaredAt: artist.MBIDDeclaredAt, MBIDDeclarations: artist.MBIDDeclarations,
			Aliases: artist.Aliases, ImageUrl: imagefetch.Shareable(artist.ImageSource), Metadata: artist.Metadata,
		}
		// Older archive readers do not understand artist provenance; keep scoped IDs out of their global field.
		if artist.MBIDSource != "" {
			found := false
			if artist.MbzID != nil {
				for _, declaration := range credit.MBIDDeclarations {
					if declaration.MBID == *artist.MbzID && declaration.Source == artist.MBIDSource && declaration.DeclaredAt == artist.MBIDDeclaredAt {
						found = true
						break
					}
				}
			}
			if !found && artist.MbzID != nil {
				credit.MBIDDeclarations = append(append([]models.MBIDDeclaration(nil), credit.MBIDDeclarations...), models.MBIDDeclaration{MBID: *artist.MbzID, Source: artist.MBIDSource, DeclaredAt: artist.MBIDDeclaredAt, Instance: "selected"})
			}
			credit.MBID = nil
			credit.MBIDSource = ""
			credit.MBIDDeclaredAt = ""
		}
		credits = append(credits, credit)
	}
	return credits
}
