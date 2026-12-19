package sqlite

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/milestones"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

const awardEpoch int64 = 1704067200

// awardFixture uses only fictional profiles, catalog identities and listen timestamps.
func awardFixture(t *testing.T) *Sqlite {
	t.Helper()
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	testfixtures.Profile(t, s, 1, "listener", "Fictional listener", awardEpoch-86400)
	testfixtures.Profile(t, s, 2, "other", "Other listener", awardEpoch-86400)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO track_aliases VALUES(1,'Fictional song','User',1); INSERT INTO artist_tracks VALUES(1,1,1); INSERT INTO release_aliases VALUES(1,'Fictional record','User',1)`)
	return s
}

// awardList reads historical statistics first, exactly as both HTTP entry points do.
func awardList(t *testing.T, s *Sqlite, profile int32, zone *time.Location, now time.Time) []db.ProfileAward {
	t.Helper()
	ctx := db.WithProfile(t.Context(), profile)
	stats, err := s.ReadHistoricalStats(ctx, zone, now)
	require.NoError(t, err)
	rows, err := s.ProfileAwards(ctx, zone, now, stats.ListenCount, milestones.Rules())
	require.NoError(t, err)
	return rows
}

// awardPlays appends chronological same-recording events without touching a real database.
func awardPlays(t *testing.T, s *Sqlite, from, to int) {
	t.Helper()
	if from > to {
		return
	}
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT ? UNION ALL SELECT x+1 FROM n WHERE x<?)
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) SELECT 1,1,?+x,'award-'||x FROM n`, from, to, awardEpoch)
}

// TestPermanentAwards303 covers exact retroactive dates, incremental reads, deletion and isolation.
func TestPermanentAwards303(t *testing.T) {
	s := awardFixture(t)
	now := time.Unix(awardEpoch+100000, 0)
	awardPlays(t, s, 1, 249)
	first := awardList(t, s, 1, time.UTC, now)
	require.Equal(t, 1, s.awardsCache.fullReads)
	for _, a := range first {
		if a.ID == "plays.100" {
			require.Equal(t, awardEpoch+100, a.EarnedAt)
		}
	}
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM profile_achievements WHERE achievement_id='plays.100'`))
	for range 3 {
		require.ElementsMatch(t, first, awardList(t, s, 1, time.UTC, now))
	}
	require.Equal(t, 1, s.awardsCache.fullReads)
	require.Zero(t, s.awardsCache.deltaReads)
	awardPlays(t, s, 250, 250)
	awardList(t, s, 1, time.UTC, now)
	require.Equal(t, 1, s.awardsCache.fullReads)
	require.Equal(t, 1, s.awardsCache.deltaReads)
	require.Equal(t, int(awardEpoch+250), scalar(t, s, `SELECT earned_at FROM profile_certifications WHERE kind='track' AND tier='gold'`))
	require.Equal(t, 250, scalar(t, s, `SELECT plays_at_award FROM profile_certifications WHERE kind='track' AND tier='gold'`))
	before := awardList(t, s, 1, time.UTC, now)
	require.Empty(t, awardList(t, s, 2, time.UTC, now))
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1`)
	after := awardList(t, s, 1, time.UTC, now)
	require.Len(t, after, len(before))
	for _, a := range after {
		if a.Kind != "" {
			require.Zero(t, a.RouteID)
		}
	}
	require.Equal(t, int(awardEpoch+100), scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id='plays.100'`))
	execSQL(t, s, `DELETE FROM listening_profiles WHERE id=1`)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM profile_achievements`))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM profile_certifications`))
}

// TestCertificationBoundaries303 pins all six thresholds immediately below, at and above each limit.
func TestCertificationBoundaries303(t *testing.T) {
	for _, tc := range []struct {
		kind, tier string
		n          int
	}{{"track", "gold", 250}, {"track", "platinum", 500}, {"track", "diamond", 1000}, {"album", "gold", 500}, {"album", "platinum", 750}, {"album", "diamond", 1500}} {
		t.Run(fmt.Sprintf("%s/%s", tc.kind, tc.tier), func(t *testing.T) {
			s := awardFixture(t)
			now := time.Unix(awardEpoch+100000, 0)
			awardPlays(t, s, 1, tc.n-1)
			awardList(t, s, 1, time.UTC, now)
			require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM profile_certifications WHERE kind=? AND tier=?`, tc.kind, tc.tier))
			awardPlays(t, s, tc.n, tc.n)
			awardList(t, s, 1, time.UTC, now)
			require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM profile_certifications WHERE kind=? AND tier=?`, tc.kind, tc.tier))
			require.Equal(t, int(awardEpoch)+tc.n, scalar(t, s, `SELECT earned_at FROM profile_certifications WHERE kind=? AND tier=?`, tc.kind, tc.tier))
			require.Equal(t, tc.n, scalar(t, s, `SELECT plays_at_award FROM profile_certifications WHERE kind=? AND tier=?`, tc.kind, tc.tier))
			awardPlays(t, s, tc.n+1, tc.n+1)
			awardList(t, s, 1, time.UTC, now)
			require.Equal(t, int(awardEpoch)+tc.n, scalar(t, s, `SELECT earned_at FROM profile_certifications WHERE kind=? AND tier=?`, tc.kind, tc.tier))
		})
	}
}

// TestAwardCalendarAndFallback303 covers civil dates, future events, undated counts and late imports.
func TestAwardCalendarAndFallback303(t *testing.T) {
	s := awardFixture(t)
	for i := range 7 {
		execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`, awardEpoch+int64(i)*86400+3600, fmt.Sprint("day-", i))
	}
	now := time.Unix(awardEpoch+6*86400, 0)
	awardList(t, s, 1, time.UTC, now)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM profile_achievements WHERE achievement_id='days.7'`))
	awardList(t, s, 1, time.UTC, now.Add(2*time.Hour))
	for _, id := range []string{"days.7", "streak.7"} {
		require.Equal(t, int(awardEpoch+6*86400+3600), scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id=?`, id))
	}
	// Newly imported undated plays count toward volume, but do not invent calendar dates.
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<100)
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) SELECT 1,1,0,'undated-'||x FROM n`)
	awardList(t, s, 1, time.UTC, now.Add(2*time.Hour))
	require.Equal(t, int(awardEpoch+3600), scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id='plays.100'`))
	// A date already stored is immutable even when an earlier retroactive crossing is imported.
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,'backdated')`, awardEpoch-86400)
	awardList(t, s, 1, time.UTC, now.Add(2*time.Hour))
	require.Equal(t, int(awardEpoch+3600), scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id='plays.100'`))
	require.Equal(t, 8, scalar(t, s, `SELECT COUNT(DISTINCT date(listened_at,'unixepoch')) FROM listens WHERE listened_at>=?`, db.DatedListenStart))
}

// TestAwardReadFailure303 rolls back every candidate if a late read or insert fails.
func TestAwardReadFailure303(t *testing.T) {
	s := awardFixture(t)
	awardPlays(t, s, 1, 1000)
	execSQL(t, s, `CREATE TRIGGER fail_award BEFORE INSERT ON profile_certifications BEGIN SELECT RAISE(ABORT,'fictional failure'); END`)
	ctx := db.WithProfile(t.Context(), 1)
	_, err := s.ProfileAwards(ctx, time.UTC, time.Unix(awardEpoch+2000, 0), 1000, milestones.Rules())
	require.Error(t, err)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM profile_achievements`))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM profile_certifications`))
	execSQL(t, s, `DROP TRIGGER fail_award`)
	awardList(t, s, 1, time.UTC, time.Unix(awardEpoch+2000, 0))
	require.Positive(t, scalar(t, s, `SELECT COUNT(*) FROM profile_achievements`))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.ProfileAwards(canceled, time.UTC, time.Now(), 1000, milestones.Rules())
	require.Error(t, err)
}

// TestAwardMigrationCopy303 upgrades a populated disposable v7 copy, preserving its source and backup.
func TestAwardMigrationCopy303(t *testing.T) {
	original, _, _ := migrationDB(t, 7)
	testfixtures.Profile(t, original, 1, "listener", "Fictional listener", awardEpoch)
	seedMusic(t, original)
	execSQL(t, original, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,'preserved')`, awardEpoch)
	dir := t.TempDir()
	target := filepath.Join(dir, "tunetrail.db")
	// VACUUM INTO copies committed WAL content without changing the populated v7 source.
	execSQL(t, original, `VACUUM main INTO ?`, target)
	buf := captureUpgradeLog(t)
	upgraded, err := bootstrap(dir, true)
	require.NoError(t, err)
	require.Contains(t, buf.String(), `"from_version":7`)
	require.Contains(t, buf.String(), `"to_version":8`)
	require.Contains(t, buf.String(), "DATABASE UPGRADE")
	conn, err := openExisting(upgraded)
	require.NoError(t, err)
	defer conn.Close()
	var version, n int
	require.NoError(t, conn.QueryRow(`SELECT MAX(version_id) FROM goose_db_version`).Scan(&version))
	require.Equal(t, 8, version)
	require.NoError(t, conn.QueryRow(`SELECT COUNT(*) FROM listens WHERE event_id='preserved'`).Scan(&n))
	require.Equal(t, 1, n)
	require.NoError(t, conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('profile_achievements','profile_certifications')`).Scan(&n))
	require.Equal(t, 2, n)
	require.Equal(t, 7, scalar(t, original, `SELECT MAX(version_id) FROM goose_db_version`))
	backups, err := filepath.Glob(target + ".pre-upgrade-*.bak")
	require.NoError(t, err)
	require.Len(t, backups, 1)
	// Downgrades follow the existing verified-backup-only convention, never destructive DROP statements.
	_, provider, _ := migrationDB(t, 8)
	_, err = provider.Down(t.Context())
	require.ErrorContains(t, err, "restore_verified_backup_before_downgrade")
}

// TestAwardIdentitiesAndTime303 follows canonical recording identity, linked artist unions and played duration.
func TestAwardIdentitiesAndTime303(t *testing.T) {
	s := awardFixture(t)
	execSQL(t, s, `INSERT INTO occurrences(id,recording_id,presented_title) SELECT 99,recording_id,'Another release occurrence' FROM occurrences WHERE id=1;
 INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(99,0,'Artist',1);
 INSERT INTO artist_tracks VALUES(1,1,0) ON CONFLICT DO NOTHING`)
	// Alternating occurrences still cross a single track's Gold threshold at play 250.
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<250)
 INSERT INTO listens(profile_id,track_id,listened_at,event_id,duration_played) SELECT 1,CASE WHEN x%2=0 THEN 99 ELSE 1 END,?+x,'identity-'||x,60 FROM n`, awardEpoch)
	rows := awardList(t, s, 1, time.UTC, time.Unix(awardEpoch+1000, 0))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM profile_certifications WHERE kind='track'`))
	require.Equal(t, int(awardEpoch+60), scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id='time.60'`))
	for _, a := range rows {
		if a.Kind == "track" {
			require.Equal(t, int64(1), a.EntityID)
			require.Equal(t, int64(1), a.RouteID)
		}
	}
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM profile_achievements WHERE achievement_id='tracks.25'`))
	// A source read failure is observed before any candidate is written.
	fresh := awardFixture(t)
	awardPlays(t, fresh, 1, 100)
	execSQL(t, fresh, `DROP TABLE artist_tracks`)
	_, err := fresh.ProfileAwards(db.WithProfile(t.Context(), 1), time.UTC, time.Unix(awardEpoch+1000, 0), 100, milestones.Rules())
	require.Error(t, err)
	require.Zero(t, scalar(t, fresh, `SELECT COUNT(*) FROM profile_achievements`))
}

// TestAwardCivilDST303 counts local dates across a 23-hour day, independently of elapsed hours.
func TestAwardCivilDST303(t *testing.T) {
	s := awardFixture(t)
	zone, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	first := time.Date(2024, 3, 7, 23, 30, 0, 0, zone)
	for i := range 7 {
		execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`, first.AddDate(0, 0, i).Unix(), fmt.Sprint("dst-", i))
	}
	awardList(t, s, 1, zone, first.AddDate(0, 0, 7))
	require.Equal(t, int(first.AddDate(0, 0, 6).Unix()), scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id='streak.7'`))
}

// TestAwardDistinctCrossings303 reconstructs dates for distinct entities, registered time and calendar metrics.
func TestAwardDistinctCrossings303(t *testing.T) {
	s := awardFixture(t)
	for i := range 30 {
		id := i + 10
		execSQL(t, s, `INSERT INTO artists(id) VALUES(?)`, id)
		execSQL(t, s, `INSERT INTO releases(id) VALUES(?)`, id)
		execSQL(t, s, `INSERT INTO tracks(id,release_id,duration) VALUES(?,?,180)`, id, id)
		execSQL(t, s, `INSERT INTO artist_tracks VALUES(?,?,1)`, id, id)
		execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,?,?,?)`, id, awardEpoch+int64(i)*86400, fmt.Sprint("distinct-", i))
	}
	awardList(t, s, 1, time.UTC, time.Unix(awardEpoch+31*86400, 0))
	for id, day := range map[string]int{"tracks.25": 24, "artists.10": 9, "albums.10": 9, "time.60": 19, "days.7": 6, "streak.7": 6} {
		require.Equal(t, int(awardEpoch)+day*86400, scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id=?`, id), id)
	}
}

// TestAllAwardDates303 reconstructs every catalog date from a fictional 100001-event history.
// Independent event positions exercise identities, duration and civil-day crossings together.
func TestAllAwardDates303(t *testing.T) {
	s := awardFixture(t)
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT 2 UNION ALL SELECT x+1 FROM n WHERE x<2000) INSERT INTO artists(id) SELECT x FROM n`)
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT 2 UNION ALL SELECT x+1 FROM n WHERE x<1500) INSERT INTO releases(id) SELECT x FROM n`)
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT 2 UNION ALL SELECT x+1 FROM n WHERE x<10000) INSERT INTO tracks(id,release_id,duration) SELECT x,(x-1)%1500+1,180 FROM n`)
	execSQL(t, s, `INSERT INTO artist_tracks SELECT (id-1)%2000+1,id,1 FROM tracks WHERE id>1`)
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<100001)
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) SELECT 1,(x-1)%10000+1,?+((x-1)/90)*86400+(x-1)%90,'all-'||x FROM n`, awardEpoch)
	rows := awardList(t, s, 1, time.UTC, time.Unix(awardEpoch+1200*86400, 0))
	require.Len(t, rows, 35)
	for _, rule := range milestones.Rules() {
		event := rule.Threshold
		switch rule.Metric {
		case "time":
			event = (rule.Threshold + 2) / 3
		case "days", "streak":
			event = (rule.Threshold-1)*90 + 1
		}
		want := awardEpoch + ((event-1)/90)*86400 + (event-1)%90
		require.Equal(t, int(want), scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id=?`, rule.ID), rule.ID)
	}
	require.Equal(t, 1, s.awardsCache.fullReads)
	awardList(t, s, 1, time.UTC, time.Unix(awardEpoch+1200*86400, 0))
	require.Equal(t, 1, s.awardsCache.fullReads)
}

// TestUndatedAwardFallback303 uses profile creation only when no reliable event date exists.
func TestUndatedAwardFallback303(t *testing.T) {
	s := awardFixture(t)
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<100)
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) SELECT 1,1,0,'fallback-'||x FROM n`)
	awardList(t, s, 1, time.UTC, time.Unix(awardEpoch+1000, 0))
	require.Equal(t, int(awardEpoch-86400), scalar(t, s, `SELECT earned_at FROM profile_achievements WHERE achievement_id='plays.100'`))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM profile_achievements WHERE achievement_id IN ('days.7','streak.7')`))
}

// TestCertificationOccurrencePrivacy303 never borrows another profile's received track title.
func TestCertificationOccurrencePrivacy303(t *testing.T) {
	s := awardFixture(t)
	execSQL(t, s, `UPDATE occurrences SET presented_title='PRIVATE OTHER TITLE' WHERE id=1;
 INSERT INTO occurrences(id,recording_id,presented_title) SELECT 99,recording_id,'Public own title' FROM occurrences WHERE id=1;
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(2,1,1704067200,'private-other')`)
	execSQL(t, s, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<250)
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) SELECT 1,99,?+x,'public-own-'||x FROM n`, awardEpoch)
	now := time.Unix(awardEpoch+1000, 0)
	rows := awardList(t, s, 1, time.UTC, now)
	var certification *db.ProfileAward
	for i := range rows {
		if rows[i].Kind == "track" {
			certification = &rows[i]
		}
	}
	require.NotNil(t, certification)
	require.Equal(t, "Public own title", certification.Name)
	require.Equal(t, int64(99), certification.RouteID)
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1`)
	rows = awardList(t, s, 1, time.UTC, now)
	for _, a := range rows {
		if a.Kind == "track" {
			require.Equal(t, "#1", a.Name)
			require.Zero(t, a.RouteID)
		}
	}
	require.Empty(t, awardList(t, s, 2, time.UTC, now))
}
