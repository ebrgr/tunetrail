package sqlite

import (
	"database/sql"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// trackedFileStore opens a database file the way New does, returning its data source name too.
func trackedFileStore(t *testing.T, path string) (*Sqlite, string) {
	t.Helper()
	dsn := sqliteURI(path) + "?mode=rw&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"
	trackChanges(dsn)
	database, err := sql.Open("sqlite", dsn)
	require.NoError(t, err)
	require.NoError(t, database.Ping())
	s, err := newStatsStore(database, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(t.Context()) })
	return s, dsn
}

// ISSUE-395: only writes that can change a listening page move the data version.
func TestDataVersionIgnoresUnrelatedWrites(t *testing.T) {
	path, err := bootstrap(t.TempDir(), true)
	require.NoError(t, err)
	s, dsn := trackedFileStore(t, path)
	version := func() int64 {
		t.Helper()
		v, err := s.dataVersion(t.Context())
		require.NoError(t, err)
		return v
	}
	unchanged := func(query string) {
		t.Helper()
		before := version()
		execSQL(t, s, query)
		require.Equal(t, before, version(), query)
	}
	changed := func(query string) {
		t.Helper()
		before := version()
		execSQL(t, s, query)
		require.Greater(t, version(), before, query)
	}

	execSQL(t, s, `INSERT OR IGNORE INTO users(id,username,password) VALUES(90,'tracker','x')`)
	unchanged(`INSERT INTO sessions(id,user_id,created_at,expires_at) VALUES('s',90,1,2)`)
	unchanged(`DELETE FROM sessions`)
	changed(`INSERT INTO metadata_sources(source,instance) VALUES('one','i'),('two','i')`)
	changed(`UPDATE metadata_sources SET instance='j' WHERE source='one'`)
	// A DELETE without WHERE must not slip past through the truncate optimization.
	changed(`INSERT INTO server_metadata_rules SELECT * FROM server_metadata_rules WHERE 0; DELETE FROM metadata_sources`)
	// A cascade from an unrelated table into a related one still counts.
	changed(`DELETE FROM users WHERE id=90`)

	// Nothing is published by a rolled back write.
	before := version()
	tx, err := s.db.Begin()
	require.NoError(t, err)
	_, err = tx.Exec(`INSERT INTO metadata_sources(source,instance) VALUES('rolled','back')`)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.Equal(t, before, version())

	// A writer outside this process has no hooks; data_version still reports it.
	other, err := sql.Open("sqlite", dsn+"&_pragma=cache_size(-1000)")
	require.NoError(t, err)
	defer other.Close()
	before = version()
	_, err = other.Exec(`INSERT INTO metadata_sources(source,instance) VALUES('outside','process')`)
	require.NoError(t, err)
	require.Greater(t, version(), before)

	// While new commits cannot be proven visible, no number is ever repeated.
	execSQL(t, s, `INSERT INTO metadata_sources(source,instance) VALUES('before','lock')`)
	lock, err := other.Conn(t.Context())
	require.NoError(t, err)
	defer lock.Close()
	_, err = lock.ExecContext(t.Context(), `BEGIN IMMEDIATE`)
	require.NoError(t, err)
	first, second := version(), version()
	require.Negative(t, first)
	require.NotEqual(t, first, second)
	_, err = lock.ExecContext(t.Context(), `ROLLBACK`)
	require.NoError(t, err)
	require.Positive(t, version())
}

// ISSUE-395: chart rows are reused until related data changes, and follow it when it does.
func TestMetadataChartsReusedUntilRelatedWrite(t *testing.T) {
	fixture := convertedOccurrenceFixture(t)
	_, occurrence, _, _ := absenceAdmitTrack(t, fixture, "Charted", "Artist", "Album", time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC).Unix())
	execSQL(t, fixture, `INSERT OR IGNORE INTO metadata_sources(source,instance) VALUES('manual','local')`)
	s, _ := trackedFileStore(t, databaseFile(t, fixture))
	ctx := db.WithProfile(t.Context(), 1)
	all := db.Timeframe{Period: db.PeriodAllTime, Timezone: time.UTC}
	genres := func() []string {
		t.Helper()
		rows, err := s.MetadataCharts(ctx, all)
		require.NoError(t, err)
		var out []string
		for _, row := range rows {
			if row.Chart == "genres" {
				out = append(out, row.Value)
			}
		}
		return out
	}
	addGenre := func(genre string) {
		execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at)
			SELECT 1,?,id,'genre',?,'2026-01-01T00:00:00Z' FROM metadata_sources WHERE source='manual'`, occurrence, genre)
	}
	addGenre("rock")
	require.Equal(t, []string{"rock"}, genres())
	require.Len(t, s.chartsCache.entries, 1)

	// Poison the stored rows to tell a reuse from a new computation.
	for key, entry := range s.chartsCache.entries {
		entry.rows = []db.MetadataChartRow{{Chart: "genres", Value: "cached"}}
		s.chartsCache.entries[key] = entry
	}
	execSQL(t, s, `UPDATE enrichment_providers SET available=1-available`)
	require.Equal(t, []string{"cached"}, genres())
	addGenre("jazz")
	require.Equal(t, []string{"jazz", "rock"}, genres())
}

// databaseFile is the path of the file behind a fixture store.
func databaseFile(t *testing.T, s *Sqlite) string {
	t.Helper()
	var path string
	require.NoError(t, s.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path))
	return path
}
