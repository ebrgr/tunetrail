package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestRewindExtras367 checks genre preference, the even split over genres, coverage
// and per-profile isolation of the two Rewind extra card readers.
func TestRewindExtras367(t *testing.T) {
	s := mergeFixture(t)
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC).Unix()
	execSQL(t, s, `UPDATE listens SET listened_at=?`, at)
	execSQL(t, s, `INSERT INTO metadata_sources VALUES(101,'manual','test'),(102,'musicbrainz','test')`)
	// Track 1: two provider genres at artist level, but a manual release genre wins.
	// Track 2: two provider artist genres, split in halves. Profile 2 has its own value.
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,artist_id,release_id,source_id,kind,value,observed_at) VALUES
 (1,1,NULL,102,'genre','rock','2026'),(1,1,NULL,102,'genre','pop','2026'),(1,NULL,1,101,'genre',' Samba ','2026'),
 (1,2,NULL,102,'genre','jazz','2026'),(1,2,NULL,102,'genre','funk','2026'),(1,2,NULL,102,'tag','ignored','2026'),
 (2,1,NULL,102,'genre','metal','2026')`)
	tf := db.Timeframe{From: time.Unix(at-1, 0), To: time.Unix(at+1, 0), Resolved: true}
	got, err := s.RewindGenreListens(db.WithProfile(t.Context(), 1), tf)
	require.NoError(t, err)
	require.EqualValues(t, 2, got.Total)
	weights := map[string]float64{}
	for _, row := range got.Rows {
		require.Equal(t, at, row.ListenedAt)
		weights[row.Genre] += row.Weight
	}
	require.Equal(t, map[string]float64{"samba": 1, "jazz": 0.5, "funk": 0.5}, weights)

	// Cross-check with MetadataCharts: the same genre set, and split weights that add up
	// to the covered listens of its genres chart.
	charts, err := s.MetadataCharts(db.WithProfile(t.Context(), 1), tf)
	require.NoError(t, err)
	chartGenres := map[string]bool{}
	var covered float64
	for _, row := range charts {
		if row.Chart == "genres" {
			chartGenres[row.Value], covered = true, float64(row.Covered)
		}
	}
	var sum float64
	for genre, w := range weights {
		require.True(t, chartGenres[genre], genre)
		sum += w
	}
	require.Len(t, chartGenres, len(weights))
	require.InDelta(t, covered, sum, 1e-9)

	beta, err := s.RewindGenreListens(db.WithProfile(t.Context(), 2), tf)
	require.NoError(t, err)
	require.Len(t, beta.Rows, 1)
	require.Equal(t, "metal", beta.Rows[0].Genre)

	artists, err := s.RewindArtistListens(db.WithProfile(t.Context(), 1), tf)
	require.NoError(t, err)
	require.Equal(t, []db.ArtistListen{{ListenedAt: at, Artist: "One", Count: 1}, {ListenedAt: at, Artist: "Two", Count: 1}}, artists)

	// Undated listens stay out of both readers and of the total, also in all time.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,0),(1,2,100)`)
	all := db.Timeframe{Period: db.PeriodAllTime}
	everything, err := s.RewindGenreListens(db.WithProfile(t.Context(), 1), all)
	require.NoError(t, err)
	require.EqualValues(t, 2, everything.Total)
	for _, row := range everything.Rows {
		require.Equal(t, at, row.ListenedAt)
	}
	dated, err := s.RewindArtistListens(db.WithProfile(t.Context(), 1), all)
	require.NoError(t, err)
	require.Len(t, dated, 2)

	_, err = s.RewindArtistListens(t.Context(), tf)
	require.Error(t, err)
}
