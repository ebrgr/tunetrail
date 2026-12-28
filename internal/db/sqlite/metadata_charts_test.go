package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestMetadataChartsPrecedence keeps genres distinct and manual values authoritative.
func TestMetadataChartsPrecedence(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO metadata_sources VALUES(101,'manual','test'),(102,'musicbrainz','test');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,102,'genre','Rock','2026'),(1,1,102,'genre','Jazz','2026'),(1,1,101,'genre','Manual','2026'),(2,1,102,'genre','Other profile','2026'),(1,1,102,'first_recording_date','1985-02','2026');
 INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at) VALUES(1,1,102,'genre','Album','2026'),(1,1,102,'release_date','2001','2026')`)
	rows := metadataCounts212(t, s, db.Timeframe{Period: db.PeriodAllTime})
	require.Contains(t, rows, db.MetadataChartRow{Chart: "genres", Value: "manual", Count: 1, Covered: 1})
	require.Contains(t, rows, db.MetadataChartRow{Chart: "decades", Value: "1980s", Count: 1, Covered: 1})
	for _, row := range rows {
		require.NotEqual(t, "other profile", row.Value)
		require.NotEqual(t, "album", row.Value)
	}
}

// TestMetadataChartsDistinctValues covers multiple genres, duplicate sources and credited countries.
func TestMetadataChartsDistinctValues(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `DELETE FROM listens; INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,100),(1,1,101),(2,1,100);
 INSERT INTO occurrence_credits(occurrence_id,position,artist_id,name) VALUES(1,0,1,'First'),(1,1,2,'Second'),(1,2,1,'Repeated');
 INSERT INTO metadata_sources VALUES(101,'one','test'),(102,'two','test');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'genre','Rock','2026'),(1,1,102,'genre','rock','2026'),(1,1,101,'genre','Jazz','2026'),(1,1,101,'tag','Not a genre','2026');
 INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES(1,1,101,'artist_origin_country','BR','2026'),(1,2,101,'artist_origin_country','BR','2026'),(1,2,102,'artist_origin_country','US','2026');
 INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at) VALUES(1,1,101,'first_release_date','1959','2026'),(1,1,101,'release_date','2020-02','2026')`)
	rows := metadataCounts212(t, s, db.Timeframe{Period: db.PeriodAllTime})
	for _, row := range []db.MetadataChartRow{{Chart: "genres", Value: "rock", Count: 2, Covered: 2}, {Chart: "genres", Value: "jazz", Count: 2, Covered: 2}, {Chart: "countries", Value: "BR", Count: 2, Covered: 2}, {Chart: "countries", Value: "US", Count: 2, Covered: 2}, {Chart: "decades", Value: "Pre-1960", Count: 2, Covered: 2}} {
		require.Contains(t, rows, row)
	}
	require.Len(t, rows, 5)
	bounded, err := s.MetadataCharts(db.WithProfile(t.Context(), 1), db.Timeframe{FromUnix: 100, ToUnix: 100})
	require.NoError(t, err)
	// All-time metadata totals remain above; a period excludes undated events.
	require.Empty(t, bounded)
	// Preserve the original within-period coverage assertions on reliably dated events.
	execSQL(t, s, `UPDATE listens SET listened_at=listened_at+31536000`)
	bounded, err = s.MetadataCharts(db.WithProfile(t.Context(), 1), db.Timeframe{FromUnix: db.DatedListenStart + 100, ToUnix: db.DatedListenStart + 100})
	require.NoError(t, err)
	require.Len(t, bounded, 5)
	for _, row := range bounded {
		require.EqualValues(t, 1, row.Count)
		require.EqualValues(t, 1, row.Covered)
	}
}

// TestMetadataLevelFallback212 exercises level precedence independently of manual-source precedence.
func TestMetadataLevelFallback212(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO metadata_sources VALUES(101,'automatic','test');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'genre','Recording','2026');
 INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at) VALUES(1,1,101,'genre','Album','2026');
 INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES(1,1,101,'genre','Artist','2026')`)
	for _, level := range []struct{ value, column string }{{"recording", "occurrence_id"}, {"album", "release_id"}, {"artist", "artist_id"}} {
		rows := metadataCounts212(t, s, db.Timeframe{Period: db.PeriodAllTime})
		require.Equal(t, []db.MetadataChartRow{{Chart: "genres", Value: level.value, Count: 1, Covered: 1}}, rows)
		execSQL(t, s, `DELETE FROM descriptive_metadata WHERE `+level.column+`=1`)
	}
}

// TestMetadataDateFallback212 checks manual precedence and every supported partial-date fallback.
func TestMetadataDateFallback212(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO metadata_sources VALUES(101,'automatic','test'),(102,'manual','test');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'first_recording_date','1985-02-03','2026'),(1,1,101,'recording_year','1995','2026');
 INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at) VALUES(1,1,101,'first_release_date','2005-02','2026'),(1,1,101,'release_date','2015','2026'),(1,1,102,'release_date','2025','2026')`)
	for _, step := range []struct{ decade, remove string }{{"2020s", "source_id=102"}, {"1980s", "kind='first_recording_date'"}, {"1990s", "kind='recording_year'"}, {"2000s", "kind='first_release_date'"}, {"2010s", "kind='release_date'"}} {
		rows := metadataCounts212(t, s, db.Timeframe{Period: db.PeriodAllTime})
		require.Equal(t, []db.MetadataChartRow{{Chart: "decades", Value: step.decade, Count: 1, Covered: 1}}, rows)
		execSQL(t, s, `DELETE FROM descriptive_metadata WHERE `+step.remove)
	}
}

// metadataCounts212 isolates count assertions from the separately tested winner-header presentation.
func metadataCounts212(t *testing.T, s *Sqlite, tf db.Timeframe) []db.MetadataChartRow {
	t.Helper()
	rows, err := s.MetadataCharts(db.WithProfile(t.Context(), 1), tf)
	require.NoError(t, err)
	for i := range rows {
		rows[i].Album = nil
	}
	return rows
}
