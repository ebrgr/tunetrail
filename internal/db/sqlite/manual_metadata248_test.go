package sqlite

import (
	"database/sql"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/stretchr/testify/require"
)

// TestManualFields248 verifies every editable field survives a later provider write and clears independently.
func TestManualFields248(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	_, track, release, artists := absenceAdmitTrack(t, s, "Fictional Song", "Fictional Artist", "Fictional Release", 1700000000)
	item := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: track}
	for _, test := range []struct {
		kind                             db.EnrichmentAbsenceKind
		id                               int64
		entity, field, manual, automatic string
	}{
		{db.EnrichmentAbsenceTrack, track, "recording", "genre", "Manual Jazz", "Automatic Rock"},
		{db.EnrichmentAbsenceTrack, track, "recording", "tag", "Personal", "Automatic"},
		{db.EnrichmentAbsenceTrack, track, "recording", "recording_year", "1999", "2020"},
		{db.EnrichmentAbsenceTrack, track, "recording", "first_recording_date", "1999-01-02", "2020-01-02"},
		{db.EnrichmentAbsenceRelease, release, "release", "genre", "Release Jazz", "Release Rock"},
		{db.EnrichmentAbsenceRelease, release, "release", "tag", "Release Personal", "Release Automatic"},
		{db.EnrichmentAbsenceRelease, release, "release", "release_date", "2001-02", "2020-02"},
		{db.EnrichmentAbsenceRelease, release, "release", "first_release_date", "2000", "2010"},
		{db.EnrichmentAbsenceArtist, artists[0], "artist", "genre", "Artist Jazz", "Artist Rock"},
		{db.EnrichmentAbsenceArtist, artists[0], "artist", "tag", "Artist Personal", "Artist Automatic"},
		{db.EnrichmentAbsenceArtist, artists[0], "artist", "artist_origin_country", "BR", "US"},
	} {
		t.Run(string(test.kind)+"/"+test.field, func(t *testing.T) {
			field := db.MetadataReviewField{Entity: db.EnrichmentAbsenceRef{Kind: test.kind, ID: test.id}, Kind: test.field, Value: test.manual}
			require.NoError(t, s.SaveManualMetadata(t.Context(), 1, item, []db.MetadataReviewField{field}))
			require.NoError(t, s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
				return writeDescriptiveDeclaration(t.Context(), tx, enrichmentClaim{profile: 1, occurrence: track, artists: map[string]int64{"Fictional Artist": artists[0]}}, "248-auto", enrichment.Declaration{Entity: test.entity, Name: "Fictional Artist", Field: test.field, Value: test.automatic, Source: "navidrome-subsonic", ObservedAt: time.Now()})
			}))
			kind := string(test.kind)
			if kind == "release" {
				kind = "album"
			}
			values, err := s.DescriptiveValues(db.WithProfile(t.Context(), 1), kind, int32(test.id))
			require.NoError(t, err)
			require.Contains(t, values, db.DescriptiveValue{Kind: test.field, Value: test.manual, Source: "manual"})
			require.NotContains(t, values, db.DescriptiveValue{Kind: test.field, Value: test.automatic, Source: "navidrome-subsonic"})
			field.Value = ""
			require.NoError(t, s.SaveManualMetadata(t.Context(), 1, item, []db.MetadataReviewField{field}))
			values, err = s.DescriptiveValues(db.WithProfile(t.Context(), 1), kind, int32(test.id))
			require.NoError(t, err)
			require.NotContains(t, values, db.DescriptiveValue{Kind: test.field, Value: test.manual, Source: "manual"})
			require.Contains(t, values, db.DescriptiveValue{Kind: test.field, Value: test.automatic, Source: "navidrome-subsonic"})
		})
	}
}
