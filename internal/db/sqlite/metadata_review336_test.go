package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestReviewDates336 consolidates legacy date aliases and preserves automatic evidence on save.
func TestReviewDates336(t *testing.T) {
	for _, tc := range []struct{ year, first, want string }{
		{"2000", "1980-05-01", "1980-05-01"}, {"1970", "1980", "1970"}, {"1990", "1990", "1990"}, {"", "1995-02", "1995-02"}, {"2005", "", "2005"},
	} {
		t.Run(tc.year+"/"+tc.first, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			_, track, release, _ := absenceAdmitTrack(t, s, "Fictional Date", "Fictional Artist", "Fictional Release", 1700000000)
			item := db.EnrichmentAbsenceRef{Kind: db.EnrichmentAbsenceTrack, ID: track}
			var eventID string
			require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT event_id FROM listens WHERE profile_id=1 AND track_id=? LIMIT 1`, track).Scan(&eventID))
			execSQL(t, s, `INSERT INTO metadata_sources(id,source,instance) VALUES(901,'fixture','fixture'),(902,'manual','local')`)
			for _, column := range []string{"occurrence_id", "release_id"} {
				id, kind, firstKind := track, "recording_year", "first_recording_date"
				if column == "release_id" {
					id, kind, firstKind = release, "release_date", "first_release_date"
				}
				if tc.year != "" {
					execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,`+column+`,source_id,kind,value,observed_at) VALUES(1,?,901,?,?,'2026')`, id, kind, tc.year)
				}
				if tc.first != "" {
					execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,`+column+`,source_id,kind,value,observed_at) VALUES(1,?,901,?,?,'2026')`, id, firstKind, tc.first)
				}
			}
			review, err := s.MetadataReview(t.Context(), 1, item)
			require.NoError(t, err)
			found := map[string]db.MetadataReviewField{}
			for _, field := range review.Fields {
				found[field.Kind] = field
			}
			require.Equal(t, tc.want, found["first_recording_date"].Value)
			require.Equal(t, tc.want, found["release_date"].Value)
			require.NotContains(t, found, "recording_year")
			require.NotContains(t, found, "first_release_date")
			// Simulate old archives with both manual aliases before editing the unified date.
			execSQL(t, s, `INSERT INTO metadata_values(profile_id,occurrence_id,recording_id,event_id,kind,value,instance,source,observed_at) VALUES(1,?1,(SELECT recording_id FROM occurrences WHERE id=?1),?2,'recording_year','1960','local','manual','2026')`, track, eventID)
			execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,?,902,'first_recording_date','1950','2026')`, track)
			field := found["first_recording_date"]
			field.Value = "1975-03"
			require.NoError(t, s.SaveManualMetadata(t.Context(), 1, item, []db.MetadataReviewField{field}))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE profile_id=1 AND occurrence_id=? AND source_id=902 AND kind IN ('recording_year','first_recording_date')`, track))
			require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND occurrence_id=? AND source='manual' AND kind IN ('recording_year','first_recording_date')`, track))
			reopened, err := s.MetadataReview(t.Context(), 1, item)
			require.NoError(t, err)
			for _, field := range reopened.Fields {
				if field.Kind == "first_recording_date" {
					require.Equal(t, "1975-03", field.Value)
				}
			}
			// Only an explicit manual edit changes the value; automatic date observations survive.
			expected := 0
			if tc.year != "" {
				expected = 1
			}
			require.Equal(t, expected, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE occurrence_id=? AND source_id=901 AND kind='recording_year'`, track))
		})
	}
}
