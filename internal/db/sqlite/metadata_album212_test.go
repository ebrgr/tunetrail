package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestDecadeAlbum212 checks play counts, recency within the decade, profile scope and period bounds.
func TestDecadeAlbum212(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `DELETE FROM listens;
 INSERT INTO tracks(id,release_id,duration) VALUES(3,1,120);
 INSERT INTO artist_tracks VALUES(1,3,1);
 INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,100),(1,2,200),(1,3,300),(2,1,400);
 INSERT INTO metadata_sources VALUES(101,'manual','test');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,1,101,'recording_year','1985','2026'),(1,2,101,'recording_year','1986','2026'),(1,3,101,'recording_year','2024','2026'),(2,1,101,'recording_year','1985','2026');
 UPDATE releases SET image='11111111-1111-4111-8111-111111111111' WHERE id=2`)
	winner := func(tf db.Timeframe, decade string) int32 {
		t.Helper()
		rows, err := s.MetadataCharts(db.WithProfile(t.Context(), 1), tf)
		require.NoError(t, err)
		for _, row := range rows {
			if row.Chart == "decades" && row.Value == decade {
				require.NotNil(t, row.Album)
				require.NotEmpty(t, row.Album.Title)
				require.NotEmpty(t, row.Album.Artists)
				if row.Album.ID == 2 {
					require.Contains(t, row.Album.Image.XS, "/image/profile/1/11111111-1111-4111-8111-111111111111/64x64.webp")
				}
				return row.Album.ID
			}
		}
		t.Fatal("decade missing", decade)
		return 0
	}
	all := db.Timeframe{Period: db.PeriodAllTime}
	require.EqualValues(t, 2, winner(all, "1980s"), "another decade or profile must not change the tie")
	// Calendar charts omit this fixture's undated events.
	rows, err := s.MetadataCharts(db.WithProfile(t.Context(), 1), db.Timeframe{FromUnix: 50, ToUnix: 150})
	require.NoError(t, err)
	require.Empty(t, rows)
	// The period winner still respects recency on reliably dated history.
	execSQL(t, s, `UPDATE listens SET listened_at=listened_at+31536000`)
	require.EqualValues(t, 1, winner(db.Timeframe{FromUnix: db.DatedListenStart + 50, ToUnix: db.DatedListenStart + 150}, "1980s"))
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,31536110)`)
	require.EqualValues(t, 1, winner(all, "1980s"), "play count wins over recency")
	require.EqualValues(t, 1, winner(all, "2020s"))
}

// TestDecadeWithoutRelease212 retains coverage without inventing an album for a standalone recording.
func TestDecadeWithoutRelease212(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `INSERT INTO occurrences(id,recording_id,presented_title) SELECT 3,recording_id,'Standalone' FROM occurrences WHERE id=1;
 INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,3,300);
 INSERT INTO metadata_sources VALUES(101,'manual','test');
 INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES(1,3,101,'recording_year','1995','2026')`)
	rows, err := s.MetadataCharts(db.WithProfile(t.Context(), 1), db.Timeframe{Period: db.PeriodAllTime})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "1990s", rows[0].Value)
	require.EqualValues(t, 1, rows[0].Covered)
	require.Nil(t, rows[0].Album)
}
