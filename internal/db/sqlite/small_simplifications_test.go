package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// Tests for migration 031 (ISSUE-206): the review column, the origin CHECK and the export sequence on listens.

// Schema 30 objects that migration 031 removes.
// The structures that the simplifications of ISSUE-206 replaced.
var (
	removedTables   = []string{"event_origins", "listen_export_order", "profile_ingest_review"}
	removedTriggers = []string{"trg_identity_listen_origin_insert", "trg_listen_export_order"}
)

// column reads one text column in query order.
func column(t *testing.T, s *Sqlite, query string, args ...any) []string {
	t.Helper()
	rows, err := s.db.Query(query, args...)
	require.NoError(t, err)
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		require.NoError(t, rows.Scan(&value))
		values = append(values, value)
	}
	require.NoError(t, rows.Err())
	return values
}

// insertListen adds one listen and returns the sequence number it received.
func insertListen(t *testing.T, s *Sqlite, profile, track int, event string) int {
	t.Helper()
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(?,?,500,?)`, profile, track, event)
	return scalar(t, s, `SELECT export_sequence FROM listens WHERE event_id=?`, event)
}

// pageEvents returns the event IDs of one export page and the boundary it reports.
func pageEvents(t *testing.T, s *Sqlite, profile int32, after string, through int64, limit int32) ([]string, int64) {
	t.Helper()
	items, err := s.GetExportPage(t.Context(), db.GetExportPageOpts{ProfileID: profile, AfterEventID: after, ThroughSequence: through, Limit: limit})
	require.NoError(t, err)
	var events []string
	for _, item := range items {
		events = append(events, item.Cursor)
		through = item.ThroughSequence
	}
	return events, through
}

// reopen closes a database file and opens it again, as a restart does.
func reopen(t *testing.T, s *Sqlite, path string) *Sqlite {
	t.Helper()
	if s != nil {
		require.NoError(t, s.db.Close())
	}
	conn, err := openExisting(path)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return &Sqlite{db: conn}
}

// TestSimplificationMigrationFromKoitoV2 follows the supported production path through bootstrap.
func TestSimplificationMigrationFromKoitoV2(t *testing.T) {
	v2 := seedKoitoV2(t, 2)
	source := reopenKoito(t, v2.dir)
	rowOrder := column(t, source, `SELECT user_id||':'||track_id||':'||listened_at||':'||client FROM listens ORDER BY rowid`)
	require.Len(t, rowOrder, 300)
	require.NoError(t, source.db.Close())

	upgraded := upgradeThroughBootstrap(t, v2.dir)
	v2.requireListens(t, upgraded)
	v2.requireCatalog(t, upgraded)
	require.Equal(t, rowOrder, column(t, upgraded, `SELECT p.user_id||':'||l.track_id||':'||l.listened_at||':'||l.client
		FROM listens l JOIN listening_profiles p ON p.id=l.profile_id ORDER BY l.export_sequence`))
	require.Equal(t, 300, scalar(t, upgraded, `SELECT count(DISTINCT export_sequence) FROM listens`))
	require.Equal(t, 300, scalar(t, upgraded, `SELECT seq FROM sqlite_sequence WHERE name='listens'`))
	require.Equal(t, 2, scalar(t, upgraded, `SELECT count(*) FROM listening_profiles WHERE ingest_review=1`))
	require.Equal(t, 300, scalar(t, upgraded, `SELECT count(*) FROM listens WHERE origin='legacy'`))
	for _, name := range append(slices.Clone(removedTables), removedTriggers...) {
		require.Zero(t, scalar(t, upgraded, `SELECT count(*) FROM sqlite_schema WHERE name=?`, name), name)
	}
}

// reopenKoito opens the synthetic Koito v2 file without migrating it.
func reopenKoito(t *testing.T, dir string) *Sqlite {
	t.Helper()
	conn, err := sql.Open("sqlite", sqliteURI(filepath.Join(dir, "koito.db"))+"?mode=rw")
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return &Sqlite{db: conn}
}

// TestProfileIngestReviewColumn keeps review on by default and stores each profile's own choice.
func TestProfileIngestReviewColumn(t *testing.T) {
	s, _, path := migrationDB(t, currentSchemaVersion)
	for id := 1; id <= 3; id++ {
		testfixtures.Profile(t, s, id, fmt.Sprintf("review%d", id), "Review", 0)
	}
	ctx := t.Context()
	settings := func() []bool {
		var all []bool
		for id := int32(1); id <= 3; id++ {
			enabled, err := ingestReviewEnabled(ctx, s.db, id)
			require.NoError(t, err)
			health, err := s.IngestHealth(ctx, id)
			require.NoError(t, err)
			require.Equal(t, enabled, health.ReviewEnabled)
			all = append(all, enabled)
		}
		return all
	}
	require.Equal(t, []bool{true, true, true}, settings())
	require.NoError(t, s.SetIngestReview(ctx, 2, false))
	require.Equal(t, []bool{true, false, true}, settings())
	s = reopen(t, nil, path)
	require.Equal(t, []bool{true, false, true}, settings())
	require.NoError(t, s.SetIngestReview(ctx, 2, false))
	require.NoError(t, s.SetIngestReview(ctx, 3, false))
	require.NoError(t, s.SetIngestReview(ctx, 2, true))
	require.Equal(t, []bool{true, true, false}, settings())

	// An unknown profile reads as the default, and saving for it reports that nothing was saved.
	enabled, err := ingestReviewEnabled(ctx, s.db, 99)
	require.NoError(t, err)
	require.True(t, enabled)
	require.ErrorIs(t, s.SetIngestReview(ctx, 99, false), db.ErrNotFound)
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM listening_profiles`))
	for value, want := range map[any]string{2: "CHECK constraint failed", nil: "NOT NULL constraint failed"} {
		_, err := s.db.Exec(`UPDATE listening_profiles SET ingest_review=? WHERE id=1`, value)
		require.ErrorContains(t, err, want)
	}
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM sqlite_schema WHERE name='profile_ingest_review'`))
}

// TestListenOriginCheck accepts exactly the origins that event_origins held and refuses any other writer.
func TestListenOriginCheck(t *testing.T) {
	registered := []string{"archive_restore", "lastfm_import", "legacy", "listenbrainz_api", "listenbrainz_import",
		"maloja_import", "manual", "native_import", "spotify_import"}

	s := mergeFixture(t)
	// The CHECK lists exactly the registered origins, none missing and none added.
	var ddl string
	require.NoError(t, s.db.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='table' AND name='listens'`).Scan(&ddl))
	list := regexp.MustCompile(`origin IN \(([^)]*)\)`).FindStringSubmatch(ddl)
	require.Len(t, list, 2)
	var accepted []string
	for _, quoted := range strings.Split(list[1], ",") {
		accepted = append(accepted, strings.Trim(strings.TrimSpace(quoted), "'"))
	}
	require.ElementsMatch(t, registered, accepted)
	for i, origin := range registered {
		execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,1,?,?)`, 1000+i, origin)
	}
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,2000,'defaulted')`)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE event_id='defaulted' AND origin='legacy'`))
	before := scalar(t, s, `SELECT count(*) FROM listens`)
	for _, origin := range []any{"bad", "", "Manual", "legacy ", []byte("legacy")} {
		for _, clause := range []string{``, ` ON CONFLICT DO NOTHING`} {
			err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,1,3000,?)`+clause, origin)
			require.ErrorContains(t, err, "CHECK constraint failed", "origin %q", origin)
		}
	}
	require.ErrorContains(t, s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,1,3000,NULL)`), "NOT NULL constraint failed")
	require.ErrorContains(t, s.Exec(`UPDATE listens SET origin='manual' WHERE event_id='defaulted'`), "Listen origin is immutable")
	require.Equal(t, before, scalar(t, s, `SELECT count(*) FROM listens`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM sqlite_schema WHERE name IN ('event_origins','trg_identity_listen_origin_insert')`))
}

// TestExportSequenceNeverReused follows the cases that remove the newest number: deleting listens and
// tracks, merging the catalog, deleting a profile, restarting and compacting the file.
func TestExportSequenceNeverReused(t *testing.T) {
	s, _, path := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "alpha", "Alpha", 1)
	testfixtures.Profile(t, s, 2, "beta", "Beta", 1)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO releases(id,various_artists) VALUES(2,0); INSERT INTO release_aliases VALUES(2,'Other','fixture',1);
		INSERT INTO artists(id) VALUES(2); INSERT INTO artist_aliases VALUES(2,'Second','fixture',1);
		INSERT INTO artist_releases VALUES(2,2,1);
		INSERT INTO tracks(id,release_id,duration) VALUES(2,2,100),(3,2,100);
		INSERT INTO track_aliases VALUES(1,'One','fixture',1),(2,'Two','fixture',1),(3,'Three','fixture',1);
		INSERT INTO artist_tracks VALUES(1,1,1),(2,2,1),(2,3,1)`)
	ctx := db.WithProfile(context.Background(), 1)
	highest := 0
	// next inserts a listen and requires a number above every one handed out before.
	next := func(profile, track int, event string) {
		t.Helper()
		sequence := insertListen(t, s, profile, track, event)
		require.Greater(t, sequence, highest, event)
		highest = sequence
	}
	next(1, 1, "first")
	next(1, 2, "second")
	require.NoError(t, s.DeleteListenEvent(ctx, "second"))
	next(1, 2, "after-delete")

	kept := column(t, s, `SELECT event_id||':'||export_sequence FROM listens ORDER BY export_sequence`)
	require.NoError(t, s.MergeTracks(t.Context(), 2, 1))
	require.NoError(t, s.MergeArtists(t.Context(), 2, 1, false))
	require.NoError(t, s.MergeAlbums(t.Context(), 2, 1, false))
	require.Equal(t, kept, column(t, s, `SELECT event_id||':'||export_sequence FROM listens ORDER BY export_sequence`))
	next(1, 1, "after-merge")

	next(1, 3, "doomed-track")
	require.NoError(t, s.DeleteTrack(t.Context(), 3))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE event_id='doomed-track'`))
	next(1, 1, "after-track")

	next(2, 1, "doomed-profile")
	require.NoError(t, s.DeleteListeningProfile(t.Context(), 2, "Beta", 1))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=2`))
	next(1, 1, "after-profile")

	execSQL(t, s, `DELETE FROM listens`)
	s = reopen(t, s, path)
	next(1, 1, "after-restart")

	next(1, 1, "newest")
	require.NoError(t, s.DeleteListenEvent(ctx, "newest"))
	compacted := filepath.Join(t.TempDir(), "compacted.db")
	execSQL(t, s, `VACUUM INTO ?`, compacted)
	numbers := column(t, s, `SELECT event_id||':'||export_sequence FROM listens ORDER BY export_sequence`)
	s = reopen(t, s, compacted)
	require.Equal(t, numbers, column(t, s, `SELECT event_id||':'||export_sequence FROM listens ORDER BY export_sequence`))
	next(1, 1, "after-compaction")
}

// TestExportResumesAfterInterruption stops an export after one page, changes the history, restarts the
// database and resumes it from the saved cursor and boundary.
func TestExportResumesAfterInterruption(t *testing.T) {
	s, _, path := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "alpha", "Alpha", 1)
	testfixtures.Profile(t, s, 2, "beta", "Beta", 1)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO track_aliases VALUES(1,'One','fixture',1)`)
	for _, event := range []string{"b", "h", "d", "f", "k"} {
		insertListen(t, s, 1, 1, event)
	}
	insertListen(t, s, 2, 1, "g-other-profile")
	// The newest listen of the profile holds the highest number, so the boundary is exactly it.
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=2`)

	first, boundary := pageEvents(t, s, 1, "", 0, 2)
	require.Equal(t, []string{"b", "d"}, first)
	require.EqualValues(t, scalar(t, s, `SELECT max(export_sequence) FROM listens`)+1, boundary+1)

	// The listen at the boundary disappears and new ones arrive on both sides of the cursor.
	require.NoError(t, s.DeleteListenEvent(db.WithProfile(t.Context(), 1), "k"))
	for _, event := range []string{"e-late", "z-late", "a-late"} {
		insertListen(t, s, 1, 1, event)
	}
	s = reopen(t, s, path)

	second, resumedBoundary := pageEvents(t, s, 1, "d", boundary, 1)
	require.Equal(t, []string{"f"}, second)
	require.Equal(t, boundary, resumedBoundary)
	rest, _ := pageEvents(t, s, 1, "f", boundary, 10)
	require.Equal(t, []string{"h"}, rest)

	fresh, _ := pageEvents(t, s, 1, "", 0, 10)
	require.Equal(t, []string{"a-late", "b", "d", "e-late", "f", "h", "z-late"}, fresh)
}

// TestExportPagePlan keeps each page a seek on the profile's event index, with the boundary as a filter.
func TestExportPagePlan(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "alpha", "Alpha", 1)
	testfixtures.Profile(t, s, 2, "beta", "Beta", 1)
	seedMusic(t, s)
	check := func() {
		t.Helper()
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+exportPageQuery, 1, "", 100, 1000)
		require.NoError(t, err)
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			plan = append(plan, detail)
		}
		require.NoError(t, rows.Err())
		joined := strings.Join(plan, "\n")
		require.Contains(t, joined, "SEARCH l USING INDEX sqlite_autoindex_listens_2 (profile_id=? AND event_id>?)")
		require.NotContains(t, joined, "TEMP B-TREE FOR ORDER BY")
	}
	check()
	// Statistics of a catalog much smaller than the history favor other join orders, so both are sized.
	execSQL(t, s, `WITH RECURSIVE n(i) AS (VALUES(2) UNION ALL SELECT i+1 FROM n WHERE i<3000) INSERT INTO releases(id) SELECT i FROM n;
		WITH RECURSIVE n(i) AS (VALUES(2) UNION ALL SELECT i+1 FROM n WHERE i<20000) INSERT INTO tracks(id,release_id) SELECT i,1+i%3000 FROM n;
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<60000)
		INSERT INTO listens(profile_id,track_id,listened_at) SELECT 1+i%2,1+i%20000,i FROM n;
		ANALYZE`)
	check()
}
