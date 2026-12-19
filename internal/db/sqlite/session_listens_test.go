package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestSessionListens095 checks the history order around a cursor, profile scope and durations.
func TestSessionListens095(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `DELETE FROM listens`)
	execSQL(t, s, `UPDATE tracks SET duration=180 WHERE id=1`)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,duration_played,origin) VALUES
		(1,1,100,'a',NULL,'legacy'),(1,1,200,'b',90,'spotify_import'),(1,1,200,'c',NULL,'legacy'),(1,1,300,'d',NULL,'legacy'),(2,2,250,'x',NULL,'legacy')`)
	ctx := db.WithProfile(t.Context(), 1)
	// Two listens share a second: the event ID breaks the tie, as on the history page.
	cursor := db.SessionListen{EventID: "c", TrackID: 1, ListenedAt: 200}
	older, err := s.GetSessionListens(ctx, cursor, false, 10)
	require.NoError(t, err)
	require.Equal(t, []db.SessionListen{
		{EventID: "c", TrackID: 1, ListenedAt: 200, Origin: "legacy", Duration: 180},
		{EventID: "b", TrackID: 1, ListenedAt: 200, Origin: "spotify_import", Duration: 90},
		{EventID: "a", TrackID: 1, ListenedAt: 100, Origin: "legacy", Duration: 180},
	}, older)
	newer, err := s.GetSessionListens(ctx, cursor, true, 10)
	require.NoError(t, err)
	require.Equal(t, []db.SessionListen{{EventID: "d", TrackID: 1, ListenedAt: 300, Origin: "legacy", Duration: 180}}, newer)
	limited, err := s.GetSessionListens(ctx, cursor, false, 1)
	require.NoError(t, err)
	require.Len(t, limited, 1)
}

// TestPeriodSessionListens368 checks the interval, order, limit, profile scope and that undated
// listens never reach the sessions view.
func TestPeriodSessionListens368(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `DELETE FROM listens`)
	execSQL(t, s, `UPDATE tracks SET duration=180 WHERE id=1`)
	const d = db.DatedListenStart
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id,duration_played,origin) VALUES
		(1,1,5,'undated',NULL,'legacy'),(1,1,?,'a',NULL,'legacy'),(1,1,?,'b',90,'spotify_import'),(1,1,?,'c',NULL,'legacy'),(2,2,?,'x',NULL,'legacy')`,
		d+100, d+200, d+300, d+250)
	ctx := db.WithProfile(t.Context(), 1)
	rows, err := s.GetPeriodSessionListens(ctx, 0, d+1000, false, 0)
	require.NoError(t, err)
	require.Equal(t, []db.SessionListen{
		{TrackID: 1, ListenedAt: d + 300, Duration: 180},
		{TrackID: 1, ListenedAt: d + 200, Origin: "spotify_import", Duration: 90},
		{TrackID: 1, ListenedAt: d + 100, Duration: 180},
	}, rows)
	rows, err = s.GetPeriodSessionListens(ctx, d+150, d+1000, true, 1)
	require.NoError(t, err)
	require.Equal(t, []db.SessionListen{{TrackID: 1, ListenedAt: d + 200, Origin: "spotify_import", Duration: 90}}, rows)
	rows, err = s.GetPeriodSessionListens(db.WithProfile(t.Context(), 2), 0, d+1000, false, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, d+250, rows[0].ListenedAt)
}
