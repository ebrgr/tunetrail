package sqlite

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/summary"
	"github.com/stretchr/testify/require"
)

// TestUndatedListens282 checks UTC eligibility before local-day grouping, with mixed history and profiles.
func TestUndatedListens282(t *testing.T) {
	for _, offset := range []int{-12 * 3600, 0, 5*3600 + 1800, 14 * 3600} {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			s, _ := historicalFixture(t)
			ctx := db.WithProfile(context.Background(), 1)
			zone := time.FixedZone("fixture", offset)
			cut := db.DatedListenStart
			execSQL(t, s, `DELETE FROM listens;
    INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES
    (1,1,?,60),(1,1,?,60),(1,1,?,60),(1,1,?,60),(1,1,?,60),(2,1,?,60)`,
				int64(-1), cut-1, cut, cut+1, cut+86400, cut-1)
			// The clock is two days after the cut, not the one of the fixture.
			now := time.Unix(cut+2*86400, 0)
			first, err := s.GetFirstListenUnix(ctx)
			require.NoError(t, err)
			require.Equal(t, cut, first)
			stats := assertHistoricalParity(t, s, 1, zone, now)
			require.EqualValues(t, 5, stats.ListenCount)
			require.EqualValues(t, 5, stats.MinutesListened)
			require.EqualValues(t, 3, stats.DatedMinutesListened)
			_, days, err := db.ResolveDayCount(db.Timeframe{Period: db.PeriodAllTime, Timezone: zone}, now, cut, true)
			require.NoError(t, err)
			require.Equal(t, listening.Ratio(3, days), stats.AvgDailyPlays)
			require.Equal(t, 2, stats.DaysActive)
			require.Equal(t, 2, stats.LongestStreak)
			history, err := s.GetListensPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 20, Timeframe: db.Timeframe{Period: db.PeriodAllTime}})
			require.NoError(t, err)
			require.EqualValues(t, 5, history.TotalCount)
			for _, opts := range []db.ListenActivityOpts{{ArtistID: 1}, {AlbumID: 1}, {TrackID: 1}} {
				opts.Timezone, opts.Now = zone, now
				streak, err := s.GetListenStreak(ctx, opts)
				require.NoError(t, err)
				require.Equal(t, 2, streak)
				longest, err := s.GetLongestListenStreak(ctx, opts)
				require.NoError(t, err)
				require.Equal(t, 2, longest)
			}
			// Even a 1970 local calendar can contain reliably dated UTC seconds.
			calendar, err := s.GetListenActivity(ctx, db.ListenActivityOpts{Year: 1970, Timezone: zone})
			require.NoError(t, err)
			if offset < 0 {
				require.Len(t, calendar, 1)
				require.EqualValues(t, 2, calendar[0].Listens)
			} else {
				require.Empty(t, calendar)
			}
			facts, err := s.ReadHistoricalStats(ctx, zone, now)
			require.NoError(t, err)
			require.EqualValues(t, 2, facts.UndatedListenCount)
			tf := db.Timeframe{From: time.Unix(-10, 0), To: now, Timezone: zone}
			activity, err := s.GetListenActivity(ctx, db.ListenActivityOpts{Timeframe: &tf, Timezone: zone})
			require.NoError(t, err)
			var total int64
			for _, day := range activity {
				total += day.Listens
			}
			require.EqualValues(t, 3, total)
			fingerprint, err := s.GetListeningFingerprint(ctx, tf, false)
			require.NoError(t, err)
			total = 0
			for _, n := range fingerprint.Hours {
				total += n
			}
			require.EqualValues(t, 3, total)
			interest, err := s.GetInterest(ctx, db.GetInterestOpts{TrackID: 1, Buckets: 3})
			require.NoError(t, err)
			total = 0
			for _, bucket := range interest {
				total += bucket.ListenCount
			}
			require.EqualValues(t, 3, total)
			period, err := listening.ReadStatsAt(ctx, s, tf, now)
			require.NoError(t, err)
			require.EqualValues(t, 3, period.ListenCount)
			rewind, err := summary.GenerateSummary(ctx, s, 1, db.Timeframe{Period: db.PeriodAllTime, Timezone: zone}, "All", now)
			require.NoError(t, err)
			require.Equal(t, 5, rewind.Plays)
			require.Equal(t, int(3/days), rewind.AvgMinutesPerDay)
			// Novelty keeps the original undated discovery: this is intentionally outside ISSUE-261.
			newTracks, err := s.CountNewTracks(ctx, db.Timeframe{FromUnix: cut, ToUnix: cut + 86400})
			require.NoError(t, err)
			require.Zero(t, newTracks)
			health, err := s.IngestHealth(ctx, 1)
			require.NoError(t, err)
			require.EqualValues(t, 2, health.UndatedListenCount)
			_, err = s.GetFirstListenUnix(db.WithProfile(context.Background(), 2))
			require.ErrorIs(t, err, db.ErrNotFound)
			empty := assertHistoricalParity(t, s, 2, zone, now)
			require.EqualValues(t, 1, empty.ListenCount)
			require.Zero(t, empty.AvgDailyPlays)
			require.Zero(t, empty.DaysActive)
			require.Zero(t, empty.LongestStreak)
			// A deletion invalidates both health's undated count and the Home panel.
			execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND listened_at < ?`, cut)
			after, err := s.ReadHistoricalStats(ctx, zone, now)
			require.NoError(t, err)
			require.Zero(t, after.UndatedListenCount)
		})
	}
}

// TestUndatedHealthReusesZone282 prevents diagnostics from evicting a warm Home cache in another timezone.
func TestUndatedHealthReusesZone282(t *testing.T) {
	s, _ := historicalFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	zone := time.FixedZone("fixture", -3*3600)
	now := time.Now()
	_, err := s.ReadHistoricalStats(ctx, zone, now)
	require.NoError(t, err)
	key := historicalStatsKey{1, zone.String(), db.CivilDayKey(now.In(zone))}
	_, err = s.IngestHealth(ctx, 1)
	require.NoError(t, err)
	require.Contains(t, s.statsCache.entries, key)
	require.Same(t, zone, s.statsCache.entries[key].zone)
}

// TestUndatedHealthColdCache282 ensures a cheap partial fill cannot be mistaken for complete Home facts.
func TestUndatedHealthColdCache282(t *testing.T) {
	s, _ := historicalFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	now := time.Now()
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES(1,1,?,60)`, now.Unix()-86400)
	health, err := s.IngestHealth(ctx, 1)
	require.NoError(t, err)
	require.EqualValues(t, 3, health.UndatedListenCount)
	key := historicalStatsKey{1, time.UTC.String(), db.CivilDayKey(now.UTC())}
	require.False(t, s.statsCache.entries[key].complete)
	facts, err := s.ReadHistoricalStats(ctx, time.UTC, now)
	require.NoError(t, err)
	require.EqualValues(t, 4, facts.ListenCount)
	require.EqualValues(t, 3, facts.UndatedListenCount)
	require.True(t, s.statsCache.entries[key].complete)
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND listened_at < ?`, db.DatedListenStart)
	health, err = s.IngestHealth(ctx, 1)
	require.NoError(t, err)
	require.Zero(t, health.UndatedListenCount)
	facts, err = s.ReadHistoricalStats(ctx, time.UTC, now)
	require.NoError(t, err)
	require.EqualValues(t, 1, facts.ListenCount)
	require.Zero(t, facts.UndatedListenCount)
}
