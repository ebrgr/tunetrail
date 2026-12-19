package sqlite

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/summary"
	"github.com/stretchr/testify/require"
)

// discoveryFixture gives each category an independent identity and reserves two occurrences of one recording.
func discoveryFixture(t *testing.T) *Sqlite {
	t.Helper()
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	seedIdentityHistory(t, s)
	execSQL(t, s, `DELETE FROM listens`)
	for i := 2; i <= 9; i++ {
		execSQL(t, s, `INSERT INTO artists(id) VALUES(?); INSERT INTO artist_aliases VALUES(?,?,'fixture',1);
 INSERT INTO releases(id) VALUES(?); INSERT INTO release_aliases VALUES(?,?,'fixture',1);
 INSERT INTO artist_releases VALUES(?,?,1); INSERT INTO tracks(id,release_id,duration) VALUES(?,?,180);
 INSERT INTO track_aliases VALUES(?,?,'fixture',1); INSERT INTO artist_tracks VALUES(?,?,1)`,
			i, i, fmt.Sprint("Artist ", i), i, i, fmt.Sprint("Album ", i), i, i, i, i, i, fmt.Sprint("Track ", i), i, i)
	}
	return s
}

// TestDiscoveryCutoff261 verifies candidates, full-history evidence, UTC clipping and count parity.
func TestDiscoveryCutoff261(t *testing.T) {
	s := discoveryFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	cut := db.DatedListenStart
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES
 (1,1,?),(1,1,?),(1,2,?),(1,3,?),(1,4,?),(2,2,?)`, cut-1, cut+1, cut, cut+1, cut-1, cut-1)
	for _, bounds := range []struct {
		from, to int64
		want     int64
	}{
		{cut - 100, cut - 1, 0}, {cut - 100, cut + 1, 2}, {cut, cut, 1}, {cut + 1, cut + 1, 1}, {cut + 2, cut + 3, 0},
	} {
		tf := db.Timeframe{FromUnix: bounds.from, ToUnix: bounds.to}
		for _, methods := range []struct {
			count     func(context.Context, db.Timeframe) (int64, error)
			unique    func(context.Context, db.Timeframe) (int64, error)
			discovery func(context.Context, db.Timeframe) (db.Discovery, error)
		}{{s.CountNewTracks, s.CountTracks, s.NewTrackDiscovery}, {s.CountNewAlbums, s.CountAlbums, s.NewAlbumDiscovery}, {s.CountNewArtists, s.CountArtists, s.NewArtistDiscovery}} {
			result, err := methods.discovery(ctx, tf)
			require.NoError(t, err)
			require.Equal(t, bounds.want, result.Count)
			count, err := methods.count(ctx, tf)
			require.NoError(t, err)
			require.Equal(t, result.Count, count)
			unique, err := methods.unique(ctx, tf)
			require.NoError(t, err)
			require.LessOrEqual(t, count, unique)
			require.Equal(t, unique, result.Unique)
		}
	}
	// The same UTC instant remains eligible even in the previous local year.
	for _, offset := range []int{-12, 0, 14} {
		zone := time.FixedZone(fmt.Sprint(offset), offset*3600)
		local := time.Unix(cut, 0).In(zone)
		from := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, zone)
		tf := db.Timeframe{From: from, To: from.AddDate(0, 1, 0).Add(-time.Second), Timezone: zone}
		d, err := s.NewTrackDiscovery(ctx, tf)
		require.NoError(t, err)
		require.EqualValues(t, 2, d.Count)
	}
}

// TestDiscoveryIdentityAndMutations261 proves novelty is recomputed across profiles, credits and recording occurrences.
func TestDiscoveryIdentityAndMutations261(t *testing.T) {
	s := discoveryFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Unix()
	tf := db.Timeframe{FromUnix: start, ToUnix: start + 100}
	execSQL(t, s, `INSERT INTO tracks(id,release_id) VALUES(100,2);
 UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences WHERE id=1) WHERE id=100;
 INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES
 (100,0,'Artist',1),(100,1,'Guest',3),(100,2,'Guest repeated',3);
 INSERT INTO listens(profile_id,track_id,listened_at) VALUES
 (1,1,?),(1,100,?),(1,100,?),(2,1,?)`, start, start+1, start+2, start-1)
	d, err := s.NewTrackDiscovery(ctx, tf)
	require.NoError(t, err)
	require.Equal(t, db.Discovery{Unique: 1, Count: 1, ID: 1, Plays: 3}, d)
	a, err := s.NewArtistDiscovery(ctx, tf)
	require.NoError(t, err)
	require.Equal(t, db.Discovery{Unique: 2, Count: 2, ID: 1, Plays: 3}, a)
	albums, err := s.NewAlbumDiscovery(ctx, tf)
	require.NoError(t, err)
	require.Equal(t, db.Discovery{Unique: 2, Count: 2, ID: 2, Plays: 2}, albums)
	// Retroactive import of an undated occurrence disqualifies its recording and credited artist.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,0)`)
	d, err = s.NewTrackDiscovery(ctx, tf)
	require.NoError(t, err)
	require.Zero(t, d.Count)
	a, err = s.NewArtistDiscovery(ctx, tf)
	require.NoError(t, err)
	require.Equal(t, db.Discovery{Unique: 2, Count: 1, ID: 3, Plays: 2}, a)
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND listened_at=0`)
	d, err = s.NewTrackDiscovery(ctx, tf)
	require.NoError(t, err)
	require.EqualValues(t, 1, d.Count)
	// Merging a dated discovery with an older recording removes its claim to novelty.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,2,?)`, start-10)
	require.NoError(t, s.MergeTracks(ctx, 1, 2))
	d, err = s.NewTrackDiscovery(ctx, tf)
	require.NoError(t, err)
	require.Zero(t, d.Count)
}

// TestDiscoveryLeaderOutsideTopFive261 verifies stable ties and period-only play counts.
func TestDiscoveryLeaderOutsideTopFive261(t *testing.T) {
	s := discoveryFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Unix()
	for i := 1; i <= 8; i++ {
		if i <= 6 {
			execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,?,?)`, i, start-1)
		}
		plays := 2
		if i <= 6 {
			plays = 10
		}
		for j := 0; j < plays; j++ {
			execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,?,?)`, i, start+int64(j))
		}
	}
	stats, err := summary.GenerateSummary(ctx, s, 1, db.Timeframe{FromUnix: start, ToUnix: start + 100}, "fixture", time.Unix(start+100, 0))
	require.NoError(t, err)
	require.Len(t, stats.TopTracks, 5)
	require.Equal(t, db.Discovery{Unique: 8, Count: 2, ID: 7, Plays: 2}, stats.TrackDiscovery)
	require.Equal(t, db.Discovery{Unique: 8, Count: 2, ID: 7, Plays: 2}, stats.AlbumDiscovery)
	require.Equal(t, db.Discovery{Unique: 8, Count: 2, ID: 7, Plays: 2}, stats.ArtistDiscovery)
	require.Equal(t, 8, stats.UniqueTracks)
}

// TestDiscoveryCivilPartialAndFuture261 shares the Rewind clock across DST boundaries and future events.
func TestDiscoveryCivilPartialAndFuture261(t *testing.T) {
	for _, name := range []string{"America/New_York", "America/Sao_Paulo", "Pacific/Kiritimati", "Etc/GMT+12", "UTC"} {
		t.Run(name, func(t *testing.T) {
			s := discoveryFixture(t)
			loc, err := time.LoadLocation(name)
			require.NoError(t, err)
			from := time.Date(2026, 3, 1, 0, 0, 0, 0, loc)
			now := time.Date(2026, 3, 15, 12, 0, 0, 0, loc)
			end := from.AddDate(0, 1, 0)
			execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES
 (1,1,?),(1,2,?),(1,3,?),(1,4,?),(1,5,?)`, from.Unix()-1, from.Unix(), now.Unix(), now.Unix()+1, end.Unix())
			ctx := db.WithProfile(t.Context(), 1)
			before, err := s.GetTrack(ctx, db.GetTrackOpts{ID: 2})
			require.NoError(t, err)
			stats, err := summary.GenerateSummary(ctx, s, 1, db.Timeframe{Year: 2026, Month: 3, Timezone: loc}, "fixture", now)
			require.NoError(t, err)
			require.Equal(t, 2, stats.NewTracks)
			require.Equal(t, 2, stats.UniqueTracks)
			require.Equal(t, 2, stats.Plays)
			require.Equal(t, db.Discovery{Unique: 2, Count: 2, ID: 2, Plays: 1}, stats.TrackDiscovery)
			after, err := s.GetTrack(ctx, db.GetTrackOpts{ID: 2})
			require.NoError(t, err)
			require.Equal(t, before.FirstListen, after.FirstListen)
			all, err := summary.GenerateSummary(ctx, s, 1, db.Timeframe{Period: db.PeriodAllTime, Timezone: loc}, "all", now)
			require.NoError(t, err)
			require.Equal(t, all.UniqueTracks, all.NewTracks)
		})
	}
}
