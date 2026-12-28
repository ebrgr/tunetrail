package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestListeningFingerprint262 proves grouping, credit deduplication, cutoff and profile isolation on SQLite.
func TestListeningFingerprint262(t *testing.T) {
	s := discoveryFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	cut := db.DatedListenStart
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES
 (1,1,?),(1,1,?),(1,2,?),(1,2,?),(1,2,?),(2,3,?),(1,3,?),(1,1,?)`, cut, cut+1, cut+2, cut+3, cut+4, cut+2, cut-1, cut-2)
	// A second occurrence of recording 1 and repeated credits must not create new identities.
	execSQL(t, s, `INSERT INTO occurrences(id,recording_id,presented_title) SELECT 500,recording_id,'Other edition' FROM occurrences WHERE id=1;
 INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(500,0,'A',1),(500,1,'A again',1),(500,2,'Collaborator',2);
 INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,500,?)`, cut+5)
	tf := db.Timeframe{FromUnix: cut - 10, ToUnix: cut + 5}
	got, err := s.GetListeningFingerprint(ctx, tf, true)
	require.NoError(t, err)
	require.Equal(t, int64(6), got.Plays)
	require.Equal(t, int64(2), got.Recordings)
	require.Equal(t, float64(18), got.RecordingSquares)
	// Track 1 has artist 1, track 2 artist 2, and occurrence 500 credits both once.
	require.Equal(t, int64(7), got.ArtistCredits)
	require.Equal(t, int64(4), got.TopArtistCredits)
	discovery, err := s.NewArtistDiscovery(ctx, tf)
	require.NoError(t, err)
	require.Equal(t, discovery.Count, int64(got.NewArtists))
	require.Equal(t, discovery.Unique, int64(got.Artists))
	withoutDiscovery, err := s.GetListeningFingerprint(ctx, tf, false)
	require.NoError(t, err)
	require.Zero(t, withoutDiscovery.NewArtists)
	withoutDiscovery.NewArtists = got.NewArtists
	require.Equal(t, got, withoutDiscovery)
	beta, err := s.GetListeningFingerprint(db.WithProfile(t.Context(), 2), tf, true)
	require.NoError(t, err)
	require.Equal(t, int64(1), beta.Plays)
	require.Equal(t, int64(1), beta.Recordings)
	require.Equal(t, 1, beta.NewArtists)
	empty, err := s.GetListeningFingerprint(ctx, db.Timeframe{FromUnix: cut - 10, ToUnix: cut - 1}, true)
	require.NoError(t, err)
	require.Equal(t, db.ListeningFingerprint{}, empty)
}

// TestFingerprintUnknownCredits262 keeps recording measures available without linked artists.
func TestFingerprintUnknownCredits262(t *testing.T) {
	s := discoveryFixture(t)
	execSQL(t, s, `INSERT INTO recordings(id) VALUES(800);
 INSERT INTO occurrences(id,recording_id,presented_title) VALUES(800,800,'Unlinked');
 INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(800,0,'Unknown');
 INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,800,?), (1,800,?)`, db.DatedListenStart, db.DatedListenStart+1)
	a, err := s.GetListeningFingerprint(db.WithProfile(t.Context(), 1), db.Timeframe{FromUnix: db.DatedListenStart, ToUnix: db.DatedListenStart + 1}, true)
	require.NoError(t, err)
	require.EqualValues(t, 2, a.Plays)
	require.EqualValues(t, 1, a.Recordings)
	require.Len(t, a.ActiveDates, 1)
	require.Zero(t, a.Artists)
	require.Zero(t, a.ArtistCredits)
	require.EqualValues(t, 2, a.Hours[0])
}
