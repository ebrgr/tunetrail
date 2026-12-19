package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestRankPositions093 covers the previous-period lookup: recording identity
// across different occurrences, release buckets, ties, filters and isolation.
func TestRankPositions093(t *testing.T) {
	s := mergeFixture(t)
	// The previous interval is 100-199 and the current one 200-299. Occurrences 1
	// and 5 share a recording; 6 and 7 are standalone occurrences of it.
	execSQL(t, s, `
		DELETE FROM listens;
		UPDATE tracks SET musicbrainz_id='21dce41d-297e-44ac-a3ed-73365d822185' WHERE id=1;
		INSERT INTO tracks(id,release_id) VALUES(3,1),(4,1),(5,2);
		INSERT INTO track_aliases VALUES(3,'Three','User',1),(4,'Four','User',1),(5,'Five','User',1);
		INSERT INTO artist_tracks VALUES(1,3,1),(1,4,1),(2,4,0),(2,5,1);
		UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences WHERE id=1) WHERE id=5;
		INSERT INTO occurrences(id,recording_id,presented_title)
			SELECT 6,recording_id,'Standalone' FROM occurrences WHERE id=1;
		INSERT INTO occurrences(id,recording_id,presented_title)
			SELECT 7,recording_id,'Standalone again' FROM occurrences WHERE id=1;
		INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES
			(1,3,101,'legacy'),(1,3,102,'legacy'),(1,3,103,'legacy'),
			(1,4,104,'legacy'),(1,4,105,'legacy'),(1,4,106,'legacy'),
			(1,5,107,'legacy'),(1,5,108,'legacy'),
			(1,7,109,'legacy'),
			(2,2,110,'legacy'),
			(1,3,111,'legacy'),(1,4,112,'legacy'),
			(1,1,201,'legacy');
	`)
	// ISSUE-282: shift the fixture past the undated cutoff, keeping its relative intervals.
	execSQL(t, s, `UPDATE listens SET listened_at=listened_at+31536000`)
	ctx := context.Background()
	alpha, beta := db.WithProfile(ctx, 1), db.WithProfile(ctx, 2)
	positions := func(ctx context.Context, kind string, opts db.GetItemsOpts, ids ...int32) db.RankPositions {
		t.Helper()
		opts.Timeframe = db.Timeframe{FromUnix: db.DatedListenStart + 100, ToUnix: db.DatedListenStart + 199}
		got, err := s.RankPositions(ctx, kind, opts, ids)
		require.NoError(t, err)
		return got
	}

	// Occurrence 1 was not played before, but its recording was (through 5 and 7).
	// Tracks 3 and 4 tie at first, so the shared recording is third, not second.
	got := positions(alpha, db.RankTracks, db.GetItemsOpts{}, 1, 3, 4, 2)
	require.True(t, got.Listened)
	require.Equal(t, map[int32]int64{1: 3, 3: 1, 4: 1}, got.Ranks)

	// By release, occurrence 1 (release 1) is absent; standalone matches standalone.
	release := db.GetItemsOpts{TrackGrouping: db.TrackByRelease}
	require.Equal(t, map[int32]int64{5: 3, 6: 4}, positions(alpha, db.RankTracks, release, 1, 5, 6).Ranks)

	// Filters apply to the previous interval too.
	require.Equal(t, map[int32]int64{3: 1, 4: 1}, positions(alpha, db.RankTracks, db.GetItemsOpts{AlbumID: 1}, 1, 3, 4).Ranks)
	require.Equal(t, map[int32]int64{5: 1}, positions(alpha, db.RankTracks, db.GetItemsOpts{AlbumID: 2}, 5).Ranks)

	// Another profile sees only its own events.
	other := positions(beta, db.RankTracks, db.GetItemsOpts{}, 1, 2, 3)
	require.True(t, other.Listened)
	require.Equal(t, map[int32]int64{2: 1}, other.Ranks)

	// Rankings and positions agree on the same interval, so nothing moves.
	for _, opts := range []db.GetItemsOpts{{}, release, {ArtistID: 1}} {
		opts.Page, opts.Limit, opts.Timeframe = 1, 100, db.Timeframe{FromUnix: db.DatedListenStart + 100, ToUnix: db.DatedListenStart + 199}
		tracks, err := s.GetTopTracksPaginated(alpha, opts)
		require.NoError(t, err)
		for _, item := range tracks.Items {
			found, err := s.RankPositions(alpha, db.RankTracks, opts, []int32{item.Item.ID})
			require.NoError(t, err)
			require.Equal(t, item.Rank, found.Ranks[item.Item.ID], "track %d %+v", item.Item.ID, opts)
		}
	}
	all := db.GetItemsOpts{Page: 1, Limit: 100, Timeframe: db.Timeframe{FromUnix: db.DatedListenStart + 100, ToUnix: db.DatedListenStart + 199}}
	artists, err := s.GetTopArtistsPaginated(alpha, all)
	require.NoError(t, err)
	require.NotEmpty(t, artists.Items)
	for _, item := range artists.Items {
		require.Equal(t, item.Rank, positions(alpha, db.RankArtists, db.GetItemsOpts{}, item.Item.ID).Ranks[item.Item.ID])
	}
	for _, filter := range []db.GetItemsOpts{{}, {ArtistID: int(artists.Items[0].Item.ID)}} {
		opts := all
		opts.ArtistID = filter.ArtistID
		albums, err := s.GetTopAlbumsPaginated(alpha, opts)
		require.NoError(t, err)
		require.NotEmpty(t, albums.Items)
		for _, item := range albums.Items {
			require.Equal(t, item.Rank, positions(alpha, db.RankAlbums, filter, item.Item.ID).Ranks[item.Item.ID])
		}
	}

	// An empty interval reports that there is nothing to compare with.
	empty, err := s.RankPositions(alpha, db.RankTracks, db.GetItemsOpts{Timeframe: db.Timeframe{FromUnix: db.DatedListenStart + 1, ToUnix: db.DatedListenStart + 99}}, []int32{1})
	require.NoError(t, err)
	require.False(t, empty.Listened)
	require.Empty(t, empty.Ranks)
	none, err := s.RankPositions(alpha, db.RankTracks, all, nil)
	require.NoError(t, err)
	require.False(t, none.Listened)
	_, err = s.RankPositions(alpha, "genres", all, []int32{1})
	require.Error(t, err)
}
