package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestTrackRankingsByIdentity covers shared recordings, release buckets and profile-local discovery.
func TestTrackRankingsByIdentity(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `
		DELETE FROM listens;
		INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('source',1,'test',0);
		UPDATE tracks SET musicbrainz_id='21dce41d-297e-44ac-a3ed-73365d822185' WHERE id=1;
		UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences WHERE id=1) WHERE id=2;
		INSERT INTO tracks(id,release_id) VALUES(3,1),(4,1),(5,1);
		INSERT INTO track_aliases VALUES(3,'Same title','User',1),(4,'Same title','User',1),(5,'One','User',1);
		UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences WHERE id=1) WHERE id=5;
		INSERT INTO occurrences(id,recording_id,presented_title)
			SELECT 6,recording_id,'Unreleased take' FROM occurrences WHERE id=1;
		INSERT INTO occurrences(id,recording_id,presented_title)
			SELECT 7,recording_id,'Another unreleased take' FROM occurrences WHERE id=1;
		INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES
			(1,1,100,'legacy'),(2,1,100,'legacy'),(1,2,200,'legacy'),
			(1,3,200,'legacy'),(1,4,200,'legacy'),(1,5,200,'legacy'),
			(1,6,200,'listenbrainz_api'),(1,7,200,'listenbrainz_api');
	`)
	insertReceipt(t, s, "pending")
	execSQL(t, s, `UPDATE ingest_events SET state='pending_duplicate', listened_at='200' WHERE receipt_id='pending'`)
	ctx := context.Background()
	alpha, beta := db.WithProfile(ctx, 1), db.WithProfile(ctx, 2)
	all := db.Timeframe{Period: db.PeriodAllTime}
	rank := func(ctx context.Context, opts db.GetItemsOpts) map[int32]int64 {
		t.Helper()
		opts.Page, opts.Limit, opts.Timeframe = 1, 100, all
		r, err := s.GetTopTracksPaginated(ctx, opts)
		require.NoError(t, err)
		counts := make(map[int32]int64)
		for _, v := range r.Items {
			counts[v.Item.ID] = v.Item.ListenCount
			if v.Item.ID == 6 {
				require.Zero(t, v.Item.AlbumID)
				require.Equal(t, "Unreleased take", v.Item.Title)
			}
		}
		require.EqualValues(t, len(counts), r.TotalCount)
		return counts
	}

	require.Equal(t, map[int32]int64{1: 6, 3: 1, 4: 1}, rank(ctx, db.GetItemsOpts{}))
	require.Equal(t, map[int32]int64{1: 5, 3: 1, 4: 1}, rank(alpha, db.GetItemsOpts{}))
	require.Equal(t, map[int32]int64{1: 1}, rank(beta, db.GetItemsOpts{}))
	release := db.GetItemsOpts{TrackGrouping: db.TrackByRelease}
	require.Equal(t, map[int32]int64{1: 3, 2: 1, 3: 1, 4: 1, 6: 2}, rank(ctx, release))
	require.Equal(t, map[int32]int64{1: 2, 2: 1, 3: 1, 4: 1, 6: 2}, rank(alpha, release))
	require.Equal(t, map[int32]int64{1: 1}, rank(beta, release))
	require.Equal(t, map[int32]int64{2: 1}, rank(alpha, db.GetItemsOpts{AlbumID: 2}))
	require.Equal(t, map[int32]int64{}, rank(beta, db.GetItemsOpts{AlbumID: 2}))
	require.Equal(t, map[int32]int64{1: 1}, rank(alpha, db.GetItemsOpts{ArtistID: 1}))

	// Move the complete fixture together so novelty and heard-identity assertions retain their meaning.
	execSQL(t, s, `UPDATE listens SET listened_at=listened_at+31536000`)
	period := db.Timeframe{FromUnix: db.DatedListenStart + 150, ToUnix: db.DatedListenStart + 250}
	heardTracks, err := s.CountTracks(alpha, period)
	require.NoError(t, err)
	require.EqualValues(t, 3, heardTracks)
	newTracks, err := s.CountNewTracks(alpha, period)
	require.NoError(t, err)
	require.EqualValues(t, 2, newTracks)
	newAlbums, err := s.CountNewAlbums(alpha, period)
	require.NoError(t, err)
	require.EqualValues(t, 1, newAlbums)
	newArtists, err := s.CountNewArtists(alpha, period)
	require.NoError(t, err)
	require.EqualValues(t, 1, newArtists)
	for _, count := range []func(context.Context, db.Timeframe) (int64, error){s.CountNewTracks, s.CountNewAlbums, s.CountNewArtists} {
		n, err := count(beta, period)
		require.NoError(t, err)
		require.Zero(t, n)
	}
}
