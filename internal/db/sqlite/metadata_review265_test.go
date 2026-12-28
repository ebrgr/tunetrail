package sqlite

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/stretchr/testify/require"
)

// TestManualReview265 proves profile isolation, atomic validation and manual precedence after enrichment.
func TestManualReview265(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	_, track, release, artists := absenceAdmitTrack(t, s, "Fictional Blue", "Fictional Band", "Fictional Album", 1700000000)
	item := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: track}
	review, err := s.MetadataReview(t.Context(), 1, item)
	require.NoError(t, err)
	require.Len(t, review.Fields, 5)
	fields := []db.MetadataReviewField{
		{Entity: item, Kind: "genre", Value: "Manual Jazz\nAmbient"},
		{Entity: db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceRelease, ID: release}, Kind: "release_date", Value: "2001-02"},
		{Entity: db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceArtist, ID: artists[0]}, Kind: "artist_origin_country", Value: "br"},
	}
	// Exercise tags and a full date as well as the partial release date and country.
	fields = append(fields, db.MetadataReviewField{Entity: item, Kind: "tag", Value: "Fictional Tag"}, db.MetadataReviewField{Entity: item, Kind: "first_recording_date", Value: "1999-01-02"})
	require.NoError(t, s.SaveManualMetadata(t.Context(), 1, item, fields))
	_, err = s.MetadataReview(t.Context(), 2, item)
	require.ErrorIs(t, err, db.ErrNotFound)
	require.ErrorIs(t, s.SaveManualMetadata(t.Context(), 2, item, fields), db.ErrNotFound)
	bad := append([]db.MetadataReviewField{}, fields...)
	bad[0].Value = "Would overwrite"
	bad[1].Value = "2001-02-30"
	require.ErrorIs(t, s.SaveManualMetadata(t.Context(), 1, item, bad), db.ErrInvalidInput)
	review, err = s.MetadataReview(t.Context(), 1, item)
	require.NoError(t, err)
	require.Contains(t, review.Values, db.MetadataReviewValue{Entity: item, Kind: "genre", Value: "Manual Jazz", Source: "manual", EntityName: "Fictional Blue"})
	require.Contains(t, review.Values, db.MetadataReviewValue{Entity: item, Kind: "tag", Value: "Fictional Tag", Source: "manual", EntityName: "Fictional Blue"})
	require.Contains(t, review.Values, db.MetadataReviewValue{Entity: item, Kind: "first_recording_date", Value: "1999-01-02", Source: "manual", EntityName: "Fictional Blue"})
	claim := enrichmentClaim{profile: 1, occurrence: track}
	require.NoError(t, s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		return writeDescriptiveDeclaration(t.Context(), tx, claim, "automatic", enrichment.Declaration{Entity: "recording", Field: "genre", Value: "Automatic Rock", Source: "navidrome-subsonic", ObservedAt: time.Now()})
	}))
	rows, err := s.MetadataCharts(db.WithProfile(t.Context(), 1), db.Timeframe{Period: db.PeriodAllTime})
	require.NoError(t, err)
	for _, row := range rows {
		require.NotEqual(t, "automatic rock", row.Value)
	}
	review, err = s.MetadataReview(t.Context(), 1, item)
	require.NoError(t, err)
	require.Contains(t, review.Values, db.MetadataReviewValue{Entity: item, Kind: "genre", Value: "Manual Jazz", Source: "manual", EntityName: "Fictional Blue"})
	foreign := fields[0]
	foreign.Entity.ID = 999999
	require.ErrorIs(t, s.SaveManualMetadata(t.Context(), 1, item, []db.MetadataReviewField{foreign}), db.ErrNotFound)
	require.NoError(t, s.SaveManualMetadata(t.Context(), 1, item, []db.MetadataReviewField{{Entity: item, Kind: "genre", Value: ""}}))
	review, err = s.MetadataReview(t.Context(), 1, item)
	require.NoError(t, err)
	require.Contains(t, review.Values, db.MetadataReviewValue{Entity: item, Kind: "genre", Value: "Automatic Rock", Source: "navidrome-subsonic", EntityName: "Fictional Blue"})
}

// TestHealthCrossLevelCoverage265 excludes any supported identity or metadata from the main count.
func TestHealthCrossLevelCoverage265(t *testing.T) {
	for _, level := range []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack, db.EnrichmentAbsenceRelease, db.EnrichmentAbsenceArtist} {
		t.Run(string(level), func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			calls := 0
			absenceTestRegistry(t, s, absenceTestSource{id: "navidrome-subsonic", instance: "fixture", kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls})
			_, track, release, artists := absenceAdmitTrack(t, s, "Fictional Track", "Fictional Ensemble", "Fictional Release", 1700000000)
			absenceInsertMark(t, s, 1, "navidrome-subsonic", "fixture", db.EnrichmentAbsenceTrack, track, false)
			page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
			require.NoError(t, err)
			require.EqualValues(t, 1, page.Count)
			ref := db.EnrichmentAbsenceRef{Kind: level, ID: track}
			if level == db.EnrichmentAbsenceRelease {
				ref.ID = release
			}
			if level == db.EnrichmentAbsenceArtist {
				ref.ID = artists[0]
			}
			require.NoError(t, s.SaveManualMetadata(t.Context(), 1, db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: track}, []db.MetadataReviewField{{Entity: ref, Kind: "genre", Value: "Fictional Genre"}}))
			page, err = s.EnrichmentAbsences(t.Context(), 1, 1)
			require.NoError(t, err)
			require.Zero(t, page.Count)
			require.EqualValues(t, 1, page.PartialCount)
		})
	}
}

// TestHealthProviderFailure265 never presents a failed request as a definitive empty answer.
func TestHealthProviderFailure265(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	registry := absenceTestRegistry(t, s, absenceTestSource{id: "navidrome-subsonic", instance: "fixture", kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls, lookup: func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Failed, Reason: "provider_failed"}
	}})
	_, track, _, _ := absenceAdmitTrack(t, s, "Fictional Retry", "Fictional Band", "Fictional Release", 1700000000)
	worked, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.True(t, worked)
	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.Zero(t, page.Count)
	require.Zero(t, page.PartialCount)
	require.EqualValues(t, 1, page.FailureCount)
	require.Equal(t, track, page.Failures[0].ID)
	require.Equal(t, "failed", page.Failures[0].Sources[0].State)
	require.Equal(t, "provider_failed", page.Failures[0].Sources[0].Reason)
	// A previous endpoint's failure must not be attributed to the newly configured endpoint.
	replacement := enrichment.NewRegistry()
	require.NoError(t, replacement.Register(enrichment.SubsonicDescriptor, chainProvider{"another-instance", func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Absent}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), replacement))
	page, err = s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.Zero(t, page.FailureCount)

}

// TestHealthIdentityAbsentWithMetadata265 keeps a useful year separate from missing identifiers.
func TestHealthIdentityAbsentWithMetadata265(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, chainProvider{"fixture", func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Found, Reason: "identity_missing", IdentityAbsent: true, DefinitiveAbsent: true, Declarations: []enrichment.Declaration{{Entity: "recording", Field: "recording_year", Value: "2004", Source: "navidrome-subsonic", ObservedAt: time.Now()}}}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	_, track, _, _ := absenceAdmitTrack(t, s, "Fictional Year", "Fictional Band", "Fictional Release", 1700000000)
	worked, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.True(t, worked)
	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.Zero(t, page.Count)
	require.EqualValues(t, 1, page.PartialCount)
	require.Equal(t, track, page.Partial[0].ID)
	require.Equal(t, "found", page.Partial[0].Sources[0].State)
	require.Equal(t, "identity_missing", page.Partial[0].Sources[0].Reason)
}

// TestReview265PrefillPrecedence keeps manual first and follows configured source priority per level.
func TestReview265PrefillPrecedence(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	absenceTestRegistry(t, s, absenceTestSource{id: "navidrome-subsonic", instance: "fixture", kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls}, absenceTestSource{id: "musicbrainz-search", instance: "fixture", kinds: []db.EnrichmentAbsenceKind{db.EnrichmentAbsenceTrack}, calls: &calls})
	_, track, _, artists := absenceAdmitTrack(t, s, "Fictional Priority", "Fictional Band", "Fictional Album", 1700000000)
	execSQL(t, s, `INSERT INTO metadata_sources(id,source,instance) VALUES(701,'navidrome-subsonic','fixture'),(702,'musicbrainz-search','fixture'),(703,'manual','local')`)
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES(1,?,701,'genre','Nav Genre','2026'),(1,?,702,'genre','MB Genre','2026'),(1,?,703,'tag','Personal','2026'),(1,?,701,'tag','Automatic','2026')`, artists[0], artists[0], artists[0], artists[0])
	item := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: track}
	field := func(review db.MetadataReview, kind string) db.MetadataReviewField {
		for _, value := range review.Fields {
			if value.Entity.Kind == db.EnrichmentAbsenceArtist && value.Kind == kind {
				return value
			}
		}
		t.Fatalf("missing field %s", kind)
		return db.MetadataReviewField{}
	}
	review, err := s.MetadataReview(t.Context(), 1, item)
	require.NoError(t, err)
	require.Equal(t, "Nav Genre", field(review, "genre").Value)
	require.Equal(t, "Personal", field(review, "tag").Value)
	require.Equal(t, db.EnrichmentAbsenceRelease, review.Groups[1].Entity.Kind)
	require.Equal(t, "Fictional Band", review.Artist)
	execSQL(t, s, `UPDATE enrichment_providers SET priority=1 WHERE id='musicbrainz-search'`)
	review, err = s.MetadataReview(t.Context(), 1, item)
	require.NoError(t, err)
	require.Equal(t, "MB Genre", field(review, "genre").Value)
	require.Equal(t, "Personal", field(review, "tag").Value)
}

// TestReview265ListOrderRoundTrip keeps the typed order after persistence and reopening.
func TestReview265ListOrderRoundTrip(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	_, track, _, artists := absenceAdmitTrack(t, s, "Fictional Lists", "Fictional Ensemble", "Fictional Album", 1700000000)
	item := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: track}
	artist := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceArtist, ID: artists[0]}
	require.NoError(t, s.SaveManualMetadata(t.Context(), 1, item, []db.MetadataReviewField{
		{Entity: artist, Kind: "genre", Value: " MPB; Rock,mpb ;;Jazz,ROCK, "},
		{Entity: artist, Kind: "tag", Value: " Live , calm ; LIVE; ;Calm"},
	}))
	review, err := s.MetadataReview(t.Context(), 1, item)
	require.NoError(t, err)
	found := map[string]string{}
	for _, field := range review.Fields {
		if field.Entity == artist {
			found[field.Kind] = field.Value
		}
	}
	require.Equal(t, "MPB, Rock, Jazz", found["genre"])
	require.Equal(t, "Live, calm", found["tag"])
	var genres []string
	for _, value := range review.Values {
		if value.Entity == artist && value.Kind == "genre" && value.Source == "manual" {
			genres = append(genres, value.Value)
		}
	}
	require.Equal(t, []string{"MPB", "Rock", "Jazz"}, genres)
	require.NoError(t, s.SaveManualMetadata(t.Context(), 1, item, []db.MetadataReviewField{{Entity: artist, Kind: "genre", Value: "Jazz,MPB,Rock"}}))
	review, err = s.MetadataReview(t.Context(), 1, item)
	require.NoError(t, err)
	for _, field := range review.Fields {
		if field.Entity == artist && field.Kind == "genre" {
			require.Equal(t, "Jazz, MPB, Rock", field.Value)
		}
	}
}
