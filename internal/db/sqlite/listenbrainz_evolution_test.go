package sqlite

import (
	"fmt"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestListenBrainz352ArtistEvolution checks bucket+artist grouping, credit
// names without catalog identities and the per-profile snapshot isolation.
func TestListenBrainz352ArtistEvolution(t *testing.T) {
	s := mergeFixture(t)
	// 2023-11-14 is a Tuesday; 2024-06-03 is a Monday. Both are UTC instants.
	tue := time.Date(2023, 11, 14, 12, 0, 0, 0, time.UTC).Unix()
	mon := time.Date(2024, 6, 3, 8, 0, 0, 0, time.UTC).Unix()
	execSQL(t, s, fmt.Sprintf(`UPDATE listens SET listened_at=%d`, tue))
	execSQL(t, s, fmt.Sprintf(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,%d)`, mon))
	execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(1,1,'Fictional guest')`)
	execSQL(t, s, `UPDATE artists SET musicbrainz_id='31234567-89ab-cdef-3123-456789abcdef' WHERE id=1`)
	ctx := db.WithProfile(t.Context(), 1)
	tf := db.Timeframe{From: time.Unix(tue-1, 0), To: time.Unix(mon+1, 0), Resolved: true}

	years, err := s.ListenBrainzArtistEvolution(ctx, tf, "year")
	require.NoError(t, err)
	require.EqualValues(t, 5, years.Total)
	require.Len(t, years.Items, 5)
	// Buckets and names keep a stable order; unknown credits carry a null MBID.
	require.Equal(t, "2023", years.Items[0]["bucket"])
	require.Equal(t, "Fictional guest", years.Items[0]["artist_name"])
	require.Nil(t, years.Items[0]["artist_mbid"])
	require.EqualValues(t, 1, years.Items[0]["listen_count"])
	require.Equal(t, "2023", years.Items[1]["bucket"])
	require.Equal(t, "One", years.Items[1]["artist_name"])
	require.Equal(t, "31234567-89ab-cdef-3123-456789abcdef", years.Items[1]["artist_mbid"])
	require.EqualValues(t, 1, years.Items[1]["listen_count"])
	require.Equal(t, "Two", years.Items[2]["artist_name"])
	require.EqualValues(t, 1, years.Items[2]["listen_count"])
	require.Equal(t, "2024", years.Items[3]["bucket"])
	require.EqualValues(t, 1, years.Items[3]["listen_count"])
	require.EqualValues(t, 1, years.Items[4]["listen_count"])

	// Weekdays group by strftime %w: Tuesday is 2 and Monday is 1.
	weekdays, err := s.ListenBrainzArtistEvolution(ctx, tf, "weekday")
	require.NoError(t, err)
	require.Len(t, weekdays.Items, 5)
	require.Equal(t, "1", weekdays.Items[0]["bucket"])
	require.Equal(t, "2", weekdays.Items[4]["bucket"])

	// Month days and months use their zero-padded buckets.
	days, err := s.ListenBrainzArtistEvolution(ctx, tf, "monthday")
	require.NoError(t, err)
	require.Equal(t, "03", days.Items[0]["bucket"])
	months, err := s.ListenBrainzArtistEvolution(ctx, tf, "month")
	require.NoError(t, err)
	require.Equal(t, "06", months.Items[0]["bucket"])
	require.Equal(t, "11", months.Items[4]["bucket"])

	// The other profile sees only its own history, over the shared credits.
	beta, err := s.ListenBrainzArtistEvolution(db.WithProfile(t.Context(), 2), tf, "year")
	require.NoError(t, err)
	require.EqualValues(t, 3, beta.Total)
	require.Equal(t, "2023", beta.Items[0]["bucket"])

	// Unknown units are rejected before touching the database.
	_, err = s.ListenBrainzArtistEvolution(ctx, tf, "century")
	require.Error(t, err)
}
