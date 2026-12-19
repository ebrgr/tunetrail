package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// historicalFixture includes collaborations, standalone occurrences, same-second events and two profiles.
func historicalFixture(t *testing.T) (*Sqlite, time.Time) {
	t.Helper()
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	seedIdentityHistory(t, s)
	execSQL(t, s, `INSERT INTO artists(id) VALUES(2);
		INSERT INTO artist_aliases VALUES(2,'Guest','User',1);
		INSERT INTO artist_tracks VALUES(2,1,0);
		INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(1,0,'Artist',1),(1,1,'Guest',2);
		INSERT INTO occurrences(id,recording_id,presented_title) SELECT 100,recording_id,'Standalone' FROM occurrences WHERE id=1;
		INSERT INTO listens(profile_id,track_id,listened_at,event_id,duration_played) VALUES(1,100,86401,'standalone',45)`)
	testfixtures.Profile(t, s, 3, "empty", "Empty", 0)
	return s, time.Unix(3*86400+3600, 0).UTC()
}

// assertHistoricalParity deliberately hides both optional optimizations from the reference reader.
func assertHistoricalParity(t *testing.T, s *Sqlite, profile int32, zone *time.Location, now time.Time) listening.Stats {
	t.Helper()
	ctx := db.WithProfile(context.Background(), profile)
	tf := db.Timeframe{Period: db.PeriodAllTime, Timezone: zone}
	want, err := listening.ReadStatsUncachedAt(ctx, struct{ listening.StatsStore }{historicalReader{s}}, tf, now)
	require.NoError(t, err)
	for range 2 {
		got, err := listening.ReadStatsAt(ctx, s, tf, now)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	return want
}

// TestHistoricalStatsInvalidation exercises writes that do and do not change the maximum export sequence.
func TestHistoricalStatsInvalidation(t *testing.T) {
	s, now := historicalFixture(t)
	initial := assertHistoricalParity(t, s, 1, time.UTC, now)
	require.Equal(t, int64(3), initial.ListenCount)
	require.Equal(t, int64(2), initial.TrackCount)
	require.Equal(t, int64(2), initial.ArtistCount)
	for _, profile := range []int32{2, 3} {
		assertHistoricalParity(t, s, profile, time.UTC, now)
	}
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,70,172801,'new')`)
	got := assertHistoricalParity(t, s, 1, time.UTC, now)
	require.Equal(t, initial.ListenCount+1, got.ListenCount)
	// Delete a nonmaximum sequence: MAX alone cannot detect this mutation.
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND track_id=1`)
	assertHistoricalParity(t, s, 1, time.UTC, now)
	require.NoError(t, s.MergeTracks(context.Background(), 70, 1))
	got = assertHistoricalParity(t, s, 1, time.UTC, now)
	require.Equal(t, int64(1), got.TrackCount)
	plan, err := s.PreviewCatalogMutation(context.Background(), db.CatalogPlan{Action: "split", Kind: "track", From: 100})
	require.NoError(t, err)
	require.NoError(t, s.ApplyCatalogMutation(context.Background(), plan))
	got = assertHistoricalParity(t, s, 1, time.UTC, now)
	require.Equal(t, int64(2), got.TrackCount)
	// A duration edit changes time listened without touching listens or export_sequence.
	execSQL(t, s, `UPDATE tracks SET duration=360 WHERE id=70`)
	assertHistoricalParity(t, s, 1, time.UTC, now)
	for _, zone := range []*time.Location{time.FixedZone("same-name", -3*3600), time.FixedZone("same-name", 5*3600+1800), time.UTC} {
		assertHistoricalParity(t, s, 1, zone, now)
	}
	next := assertHistoricalParity(t, s, 1, time.UTC, now.AddDate(0, 0, 1))
	// This fixture is entirely undated; advancing the day keeps its daily average zero.
	require.Zero(t, next.AvgDailyPlays)
	assertHistoricalParity(t, s, 2, time.UTC, now)
	assertHistoricalParity(t, s, 3, time.UTC, now)
}

// TestHistoricalStatsFutureEvents forbids day-cached values from hiding events that become eligible later today.
func TestHistoricalStatsFutureEvents(t *testing.T) {
	s, now := historicalFixture(t)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,'future')`, now.Add(time.Hour).Unix())
	before := assertHistoricalParity(t, s, 1, time.UTC, now)
	after := assertHistoricalParity(t, s, 1, time.UTC, now.Add(2*time.Hour))
	require.Equal(t, before.ListenCount+1, after.ListenCount)
}

// TestHistoricalStatsReloadedTimezone verifies cache hits across the location objects created by HTTP parsing.
func TestHistoricalStatsReloadedTimezone(t *testing.T) {
	s, now := historicalFixture(t)
	first, err := time.LoadLocation("America/Sao_Paulo")
	require.NoError(t, err)
	second, err := time.LoadLocation("America/Sao_Paulo")
	require.NoError(t, err)
	ctx := db.WithProfile(context.Background(), 1)
	_, err = s.ReadHistoricalStats(ctx, first, now)
	require.NoError(t, err)
	_, err = s.ReadHistoricalStats(ctx, second, now)
	require.NoError(t, err)
	key := historicalStatsKey{1, first.String(), db.CivilDayKey(now.In(first))}
	require.Same(t, first, s.statsCache.entries[key].zone, "equivalent zone rules should reuse the original fill")
}

// TestHistoricalStatsConcurrent covers concurrent fills, readers, cancellation and committed writes under the race detector.
func TestHistoricalStatsConcurrent(t *testing.T) {
	s, now := historicalFixture(t)
	ctx := db.WithProfile(context.Background(), 1)
	var wg sync.WaitGroup
	errors := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			for range 10 {
				// Health and the panel can fill partial and complete entries concurrently.
				if _, err := s.IngestHealth(ctx, 1); err != nil {
					errors <- err
					return
				}
				if _, err := s.ReadHistoricalStats(ctx, time.UTC, now); err != nil {
					errors <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := s.ReadHistoricalStats(canceled, time.UTC, now)
	require.ErrorIs(t, err, context.Canceled)
	for i := range 5 {
		require.NoError(t, s.withIngestWriter(ctx, func(w *sql.Conn) error {
			_, err := w.ExecContext(ctx, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`, now.Unix()-int64(i), fmt.Sprintf("write-%d", i))
			return err
		}))
		assertHistoricalParity(t, s, 1, time.UTC, now)
	}
}

// TestHistoricalStatsFileWrites exercises WAL commits from a second pool while readers fill/hit the cache.
func TestHistoricalStatsFileWrites(t *testing.T) {
	base, _, filename := migrationDB(t, currentSchemaVersion)
	s, err := newStatsStore(base.db, filename+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	seedIdentityHistory(t, s)
	ctx := db.WithProfile(context.Background(), 1)
	now := time.Unix(10000, 0).UTC()
	_, err = s.ReadHistoricalStats(ctx, time.UTC, now)
	require.NoError(t, err)
	writer, err := sql.Open("sqlite", filename+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	defer writer.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 4 {
		wg.Go(func() {
			for range 20 {
				v, err := s.ReadHistoricalStats(ctx, time.UTC, now)
				if err != nil {
					errs <- err
					return
				}
				if v.ListenCount < 2 || v.ListenCount > 22 {
					errs <- fmt.Errorf("unexpected count %d", v.ListenCount)
					return
				}
			}
		})
	}
	wg.Go(func() {
		for i := range 20 {
			if _, err := writer.ExecContext(ctx, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`, 100+i, fmt.Sprintf("external-%d", i)); err != nil {
				errs <- err
				return
			}
		}
	})
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	final := assertHistoricalParity(t, s, 1, time.UTC, now)
	require.Equal(t, int64(22), final.ListenCount)
}

// TestNewIdentitiesPeriodParity compares the new antijoin to first-listen grouping across every boundary and profile.
func TestNewIdentitiesPeriodParity(t *testing.T) {
	s, _ := historicalFixture(t)
	// Check both undated history and the same identities shifted onto the dated boundary.
	for _, shift := range []int64{0, db.DatedListenStart} {
		if shift != 0 {
			execSQL(t, s, `UPDATE listens SET listened_at=listened_at+?`, shift)
		}
		for _, profile := range []int32{0, 1, 2, 3} {
			ctx := db.WithProfile(context.Background(), profile)
			for _, bounds := range [][2]int64{{0, 41}, {42, 42}, {43, 86401}, {86401, 86401}, {0, 200000}} {
				tf := db.Timeframe{From: time.Unix(bounds[0]+shift, 0), To: time.Unix(bounds[1]+shift, 0)}
				from, to := db.StatisticsTimeRange(tf)
				for _, kind := range []string{"recording_id", "release_id"} {
					var want int64
					err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT o.`+kind+` FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE o.`+kind+` IS NOT NULL GROUP BY o.`+kind+` HAVING MIN(l.listened_at) BETWEEN ? AND ?)`, from.Unix(), to.Unix()).Scan(&want)
					require.NoError(t, err)
					var got int64
					if kind == "recording_id" {
						got, err = s.CountNewTracks(ctx, tf)
					} else {
						got, err = s.CountNewAlbums(ctx, tf)
					}
					require.NoError(t, err)
					require.Equal(t, want, got, "profile %d %s %v", profile, kind, bounds)
				}
			}
		}
	}
}

// historicalReader keeps the parity reference independent of the historical cache.
type historicalReader struct{ *Sqlite }

func (s historicalReader) GetLongestListenStreak(ctx context.Context, opts db.ListenActivityOpts) (int, error) {
	return s.getLongestListenStreakAt(ctx, opts, opts.Now)
}
