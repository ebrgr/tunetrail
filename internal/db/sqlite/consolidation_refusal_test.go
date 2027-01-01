package sqlite

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	migrations "github.com/ebrgr/tunetrail/db/migrations_sqlite"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	sqlite3 "modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

// directoryFiles reads every file of a data directory, ignoring the bootstrap lock and the shared memory
// index, which holds no data and which a read-only connection may create or refresh.
func directoryFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	files := map[string][]byte{}
	for _, entry := range entries {
		if name := entry.Name(); name != ".tunetrail-db.lock" && !strings.HasSuffix(name, "-shm") {
			data, err := os.ReadFile(filepath.Join(dir, name))
			require.NoError(t, err)
			files[name] = data
		}
	}
	return files
}

// TestBootstrapSchemaMark tells the consolidated schema apart by its application_id, not by its number.
func TestBootstrapSchemaMark(t *testing.T) {
	dir := t.TempDir()
	path, err := bootstrap(dir, true)
	require.NoError(t, err)
	conn := openFile(t, path)
	store := &Sqlite{db: conn}
	require.Equal(t, consolidatedApplicationID, scalar(t, store, `PRAGMA application_id`))
	// A copy made by VACUUM INTO, as every automatic backup is, keeps the mark.
	copied := filepath.Join(t.TempDir(), "tunetrail.db")
	require.NoError(t, copyDatabase(path, copied))
	saved := openFile(t, copied)
	require.NoError(t, checkDatabase(saved))
	require.Equal(t, consolidatedApplicationID, scalar(t, &Sqlite{db: saved}, `PRAGMA application_id`))
	require.NoError(t, saved.Close())
	// So does the backup API that fills the in-memory databases.
	memory, err := NewInMemory()
	require.NoError(t, err)
	defer memory.db.Close()
	require.NoError(t, checkDatabase(memory.db))

	// A later version of the same lineage is newer, not a development database.
	execSQL(t, store, `INSERT INTO goose_db_version(version_id,is_applied) VALUES(?,1)`, currentSchemaVersion+1)
	_, err = schemaVersion(conn)
	require.ErrorContains(t, err, fmt.Sprintf("unsupported schema version %d", currentSchemaVersion+1))
	require.NotErrorIs(t, err, errDevelopmentSchema)
	execSQL(t, store, `DELETE FROM goose_db_version WHERE version_id=?`, currentSchemaVersion+1)
	// Without the mark, the same layout and number are refused.
	for _, mark := range []int{0, consolidatedApplicationID + 1} {
		execSQL(t, store, fmt.Sprintf(`PRAGMA application_id=%d`, mark))
		_, err = schemaVersion(conn)
		require.ErrorIs(t, err, errDevelopmentSchema)
		require.ErrorIs(t, checkDatabase(conn), errDevelopmentSchema)
	}
}

const consolidatedName = "003_consolidated_schema.sql"

// statementEnds returns the offsets of the consolidated migration after which one statement is complete.
func statementEnds(t *testing.T, text string) []int {
	t.Helper()
	up, _, found := strings.Cut(text, "-- +goose Down")
	require.True(t, found)
	var ends []int
	offset, block := 0, false
	for _, line := range strings.SplitAfter(up, "\n") {
		offset += len(line)
		switch trimmed := strings.TrimSpace(line); {
		case trimmed == "-- +goose StatementBegin":
			block = true
		case trimmed == "-- +goose StatementEnd":
			block = false
			ends = append(ends, offset)
		case !block && !strings.HasPrefix(trimmed, "--") && strings.HasSuffix(trimmed, ";"):
			ends = append(ends, offset)
		}
	}
	return ends
}

// injectedMigrations returns the embedded migrations with a statement inserted into the consolidated one.
func injectedMigrations(t *testing.T, offset int, statement string) fs.FS {
	t.Helper()
	names, err := fs.Glob(migrations.Files, "*.sql")
	require.NoError(t, err)
	files := fstest.MapFS{}
	for _, name := range names {
		data, err := migrations.Files.ReadFile(name)
		require.NoError(t, err)
		if name == consolidatedName {
			data = []byte(string(data[:offset]) + statement + "\n" + string(data[offset:]))
		}
		files[name] = &fstest.MapFile{Data: data}
	}
	return files
}

// koitoState reads the schema, every row, the version history and the mark of a database.
func koitoState(t *testing.T, path string) map[string][]string {
	t.Helper()
	conn := openFile(t, path)
	defer conn.Close()
	state := map[string][]string{
		"schema": joinedRows(t, conn, `SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY rowid`),
		"mark":   joinedRows(t, conn, `PRAGMA application_id`),
		"check":  joinedRows(t, conn, `PRAGMA integrity_check`),
	}
	for _, table := range []string{"goose_db_version", "users", "api_keys", "sessions", "listens", "artists",
		"artist_aliases", "releases", "release_aliases", "artist_releases", "tracks", "track_aliases", "artist_tracks"} {
		state[table] = joinedRows(t, conn, `SELECT rowid,* FROM `+table+` ORDER BY rowid`)
	}
	return state
}

// upgradedState is jumpState plus the exact schema, the mark and the version history.
func upgradedState(t *testing.T, conn *sql.DB) map[string][]string {
	t.Helper()
	state := jumpState(t, conn)
	state["schema"] = joinedRows(t, conn, `SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name`)
	state["mark"] = joinedRows(t, conn, `PRAGMA application_id`)
	state["versions"] = joinedRows(t, conn, `SELECT id,version_id,is_applied FROM goose_db_version ORDER BY id`)
	return state
}

// TestConsolidatedMigrationRollsBackAtEveryStatement fails the upgrade after each statement of the file,
// with foreign keys enforced: the version 2 database stays exactly as it was, and the next start
// completes the same upgrade as an undisturbed one.
func TestConsolidatedMigrationRollsBackAtEveryStatement(t *testing.T) {
	data, err := migrations.Files.ReadFile(consolidatedName)
	require.NoError(t, err)
	ends := statementEnds(t, string(data))
	require.Greater(t, len(ends), 150)
	source := koitoFixtures[2].build(t)
	// Each file name has its own result: the legacy path also leaves its marker table.
	undisturbed := func(name string) map[string][]string {
		dir := t.TempDir()
		copyFile(t, source, filepath.Join(dir, name))
		path, err := bootstrap(dir, false)
		require.NoError(t, err)
		conn := openFile(t, path)
		defer conn.Close()
		require.NoError(t, checkDatabase(conn))
		return upgradedState(t, conn)
	}
	t.Cleanup(func() { migrationFiles = migrations.Files })
	for _, name := range []string{"tunetrail.db", "koito.db"} {
		clean := undisturbed(name)
		for i, end := range append([]int{strings.Index(string(data), "\n") + 1}, ends...) {
			// The legacy path migrates a temporary copy, so a sample of positions is enough there.
			if name == "koito.db" && i%20 != 0 && i != len(ends) {
				continue
			}
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			copyFile(t, source, path)
			before := koitoState(t, path)
			migrationFiles = injectedMigrations(t, end, "INSERT INTO tt_injected_failure VALUES(1);")
			_, err := bootstrap(dir, false)
			require.ErrorContains(t, err, "tt_injected_failure", "position %d of %s", i, name)
			require.Equal(t, before, koitoState(t, path), "position %d of %s", i, name)
			if name == "koito.db" {
				require.NoFileExists(t, filepath.Join(dir, "tunetrail.db"))
			}
			migrationFiles = migrations.Files
			published, err := bootstrap(dir, false)
			require.NoError(t, err, "retry after position %d of %s", i, name)
			conn := openFile(t, published)
			// checkDatabase would build the reference schema again for every position. The schema must be
			// exactly the one it accepted above, so only the pages and references are left to check.
			require.NoError(t, checkIntegrity(conn))
			require.Equal(t, clean, upgradedState(t, conn), "position %d of %s", i, name)
			require.NoError(t, conn.Close())
		}
	}
}

func copyFile(t *testing.T, source, destination string) {
	t.Helper()
	data, err := os.ReadFile(source)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(destination, data, 0o600))
}

// crashStatements are the places of the consolidated migration where the process is terminated: in the
// middle of the copies, after the old tables left and just before the commit.
var crashStatements = map[string]*regexp.Regexp{
	"after the profiles":    regexp.MustCompile(`(?s)INSERT INTO listening_profiles.*?FROM users;\n`),
	"after the listen copy": regexp.MustCompile(`(?s)INSERT INTO listens \(.*?ORDER BY l\.rowid;\n`),
	"after the old listens": regexp.MustCompile(`DROP TABLE listens_v2;\n`),
	"before the commit":     regexp.MustCompile(`PRAGMA application_id = [0-9]+;\n`),
}

// TestConsolidatedMigrationSurvivesCrash terminates a process in the middle of the in-place upgrade of a
// large database, in both journal modes.
func TestConsolidatedMigrationSurvivesCrash(t *testing.T) {
	source := koitoFixtures[1].build(t)
	conn := openFile(t, source)
	// Enough pages for the transaction to spill from the page cache into the database file or the WAL.
	_, err := conn.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<30000)
		INSERT INTO listens(track_id,listened_at,user_id,client) SELECT 41,i,4,'fictional-bulk' FROM n`)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	data, err := migrations.Files.ReadFile(consolidatedName)
	require.NoError(t, err)
	for _, journal := range []string{"delete", "wal"} {
		for _, place := range slices.Sorted(maps.Keys(crashStatements)) {
			t.Run(journal+" "+place, func(t *testing.T) {
				require.NotNil(t, crashStatements[place].FindIndex(data))
				dir := t.TempDir()
				path := filepath.Join(dir, "tunetrail.db")
				copyFile(t, source, path)
				prepared := openFile(t, path)
				_, err := prepared.Exec(`PRAGMA journal_mode=` + journal)
				require.NoError(t, err)
				require.NoError(t, prepared.Close())
				before := koitoState(t, path)
				cmd := exec.Command(os.Args[0], "-test.run=^TestConsolidatedCrashHelper$")
				cmd.Env = append(os.Environ(), "TUNETRAIL_CRASH_DIR="+dir, "TUNETRAIL_CRASH_PLACE="+place)
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				require.True(t, errors.As(err, &exit), "child must exit abruptly; output: %s", out)
				require.Equal(t, crashExitCode, exit.ExitCode(), "child output: %s", out)
				// Opening a copy recovers it the way the next start does, without touching the original.
				recovered := t.TempDir()
				for _, suffix := range []string{"", "-wal", "-journal"} {
					if data, err := os.ReadFile(path + suffix); err == nil {
						require.NoError(t, os.WriteFile(filepath.Join(recovered, "tunetrail.db"+suffix), data, 0o600))
					}
				}
				require.Equal(t, before, koitoState(t, filepath.Join(recovered, "tunetrail.db")))
				upgraded := upgradeThroughBootstrap(t, dir)
				require.Equal(t, 30055, scalar(t, upgraded, `SELECT count(*) FROM listens`))
				require.Equal(t, 30055, scalar(t, upgraded, `SELECT seq FROM sqlite_sequence WHERE name='listens'`))
			})
		}
	}
}

// TestConsolidatedCrashHelper is the child side of TestConsolidatedMigrationSurvivesCrash.
func TestConsolidatedCrashHelper(t *testing.T) {
	dir, place := os.Getenv("TUNETRAIL_CRASH_DIR"), os.Getenv("TUNETRAIL_CRASH_PLACE")
	if dir == "" || place == "" {
		t.Skip("helper process only")
	}
	sqlite3.MustRegisterScalarFunction("tt_test_exit", 0, func(*sqlite3.FunctionContext, []driver.Value) (driver.Value, error) {
		os.Exit(crashExitCode) // no rollback and no deferred cleanup, like a killed process
		return nil, nil
	})
	data, err := migrations.Files.ReadFile(consolidatedName)
	require.NoError(t, err)
	found := crashStatements[place].FindIndex(data)
	require.NotNil(t, found)
	migrationFiles = injectedMigrations(t, found[1], "SELECT tt_test_exit();")
	_, err = bootstrap(dir, false)
	t.Fatalf("the migration never reached %s: %v", place, err)
}

// TestBootstrapUpstreamNameOnlyForKoito accepts only a Koito database under the upstream file name, even
// when the file carries the consolidated schema and its mark.
func TestBootstrapUpstreamNameOnlyForKoito(t *testing.T) {
	path, err := bootstrap(t.TempDir(), true)
	require.NoError(t, err)
	dir := t.TempDir()
	copyFile(t, path, filepath.Join(dir, "koito.db"))
	before := directoryFiles(t, dir)
	_, err = bootstrap(dir, true)
	require.ErrorContains(t, err, fmt.Sprintf("unsupported legacy schema version %d", currentSchemaVersion))
	require.Equal(t, before, directoryFiles(t, dir))
}

// TestBootstrapRejectsAccountWithoutProfile refuses a database where an account and a profile are no
// longer paired, which the schema alone cannot prevent.
func TestBootstrapRejectsAccountWithoutProfile(t *testing.T) {
	dir := t.TempDir()
	path, err := bootstrap(dir, true)
	require.NoError(t, err)
	store := reopen(t, nil, path)
	execSQL(t, store, `INSERT INTO users(username,password,status) VALUES('orphan',X'','pending')`)
	require.NoError(t, store.db.Close())
	_, err = bootstrap(dir, true)
	require.ErrorContains(t, err, "account/profile cardinality")
}

// developmentFixture models the refusal contract: unmarked lineage, applied history and committed data.
func developmentFixture(t testing.TB, version int64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "development.db")
	conn := openFile(t, path)
	_, err := conn.Exec(`CREATE TABLE goose_db_version(id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied BOOLEAN NOT NULL, tstamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP);
		CREATE TABLE payload(value TEXT); INSERT INTO payload VALUES('committed');`)
	require.NoError(t, err)
	for v := int64(0); v <= version; v++ {
		_, err = conn.Exec(`INSERT INTO goose_db_version(version_id,is_applied) VALUES(?,1)`, v)
		require.NoError(t, err)
	}
	require.NoError(t, conn.Close())
	return path
}

// developmentDatabases leaves committed payload in a real WAL, without replaying obsolete DDL.
func developmentDatabases(t *testing.T, version int64) (database, wal []byte) {
	t.Helper()
	path := developmentFixture(t, version)
	conn := openFile(t, path)
	_, err := conn.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;
		CREATE TABLE written_only_in_wal(value TEXT); INSERT INTO written_only_in_wal VALUES('committed')`)
	require.NoError(t, err)
	database, err = os.ReadFile(path)
	require.NoError(t, err)
	wal, err = os.ReadFile(path + "-wal")
	require.NoError(t, err)
	require.NotEmpty(t, wal)
	require.NoError(t, conn.Close())
	return database, wal
}

// developmentRefusal verifies the complete error and byte-preservation contract for both file names.
func developmentRefusal(t *testing.T, version int64, database, wal []byte) {
	t.Helper()
	for _, name := range []string{"tunetrail.db", "koito.db"} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), database, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+"-wal"), wal, 0o600))
		before := directoryFiles(t, dir)
		for _, allowCreate := range []bool{true, false, true} {
			_, err := bootstrap(dir, allowCreate)
			require.ErrorIs(t, err, errDevelopmentSchema)
			require.ErrorContains(t, err, fmt.Sprintf("unsupported schema version %d:", version))
			require.ErrorContains(t, err, filepath.Join(dir, name))
			for _, advice := range []string{"left unchanged", "export every profile as JSON", "TuneTrail version that last opened it",
				"move all database files out of the data directory", "import", "schema 2 upgrades directly"} {
				require.ErrorContains(t, err, advice)
			}
			require.Equal(t, before, directoryFiles(t, dir), "no byte, backup or new database")
		}
	}
}

// TestBootstrapRefusesDevelopmentSchemas checks every unmarked version without an obsolete DDL dependency.
func TestBootstrapRefusesDevelopmentSchemas(t *testing.T) {
	for version := int64(3); version <= 33; version++ {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			database, wal := developmentDatabases(t, version)
			developmentRefusal(t, version, database, wal)
		})
	}
}

// TestSchemaLineageBoundaries distinguishes lineage from version and ignores unapplied history.
func TestSchemaLineageBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name          string
		version, mark int
		development   bool
	}{
		{"zero", 0, 0, false}, {"negative", -1, 0, false}, {"unmarked-three", 3, 0, true},
		{"wrong-mark", 3, consolidatedApplicationID + 1, true}, {"marked-three", 3, consolidatedApplicationID, false},
		{"marked-current", currentSchemaVersion, consolidatedApplicationID, false},
		{"marked-future", currentSchemaVersion + 1, consolidatedApplicationID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := openFile(t, developmentFixture(t, 0))
			_, err := conn.Exec(`DELETE FROM goose_db_version; INSERT INTO goose_db_version(version_id,is_applied) VALUES(?,1)`, tc.version)
			require.NoError(t, err)
			_, err = conn.Exec(fmt.Sprintf(`PRAGMA application_id=%d`, tc.mark))
			require.NoError(t, err)
			version, err := schemaVersion(conn)
			if tc.development {
				require.ErrorIs(t, err, errDevelopmentSchema)
			} else if tc.version < 1 || tc.version > currentSchemaVersion {
				require.ErrorContains(t, err, fmt.Sprintf("unsupported schema version %d", tc.version))
				require.NotErrorIs(t, err, errDevelopmentSchema)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.version, version)
			}
		})
	}
	conn := openFile(t, developmentFixture(t, 3))
	_, err := conn.Exec(fmt.Sprintf(`PRAGMA application_id=%d; INSERT INTO goose_db_version(version_id,is_applied) VALUES(99,0)`, consolidatedApplicationID))
	require.NoError(t, err)
	version, err := schemaVersion(conn)
	require.NoError(t, err)
	require.Equal(t, 3, version)
	_, err = conn.Exec(`DROP TABLE goose_db_version`)
	require.NoError(t, err)
	_, err = schemaVersion(conn)
	require.ErrorContains(t, err, "invalid migration history")
}

// TestSupportedLineageControls uses complete embedded layouts, never a minimal marked success fixture.
func TestSupportedLineageControls(t *testing.T) {
	for _, version := range []int64{1, 2, currentSchemaVersion} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			dir := t.TempDir()
			conn := openFile(t, filepath.Join(dir, "tunetrail.db"))
			provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.Files)
			require.NoError(t, err)
			_, err = provider.UpTo(t.Context(), version)
			require.NoError(t, err)
			require.NoError(t, conn.Close())
			path, err := bootstrap(dir, true)
			require.NoError(t, err)
			require.NoError(t, checkDatabase(openFile(t, path)))
		})
	}
}

// TestBootstrapRefusesDevelopmentSchemaBesideKoito preserves both files when the current name has unmarked lineage.
func TestBootstrapRefusesDevelopmentSchemaBesideKoito(t *testing.T) {
	source := koitoFixtures[2].build(t)
	dir := filepath.Dir(source)
	data, err := os.ReadFile(developmentFixture(t, 33))
	require.NoError(t, err)
	target := filepath.Join(dir, "tunetrail.db")
	require.NoError(t, os.WriteFile(target, data, 0o600))
	before := directoryFiles(t, dir)
	_, err = bootstrap(dir, true)
	require.ErrorIs(t, err, errDevelopmentSchema)
	require.Equal(t, before, directoryFiles(t, dir))
}

// TestBootstrapRecoversHotJournal recovers committed data before accepting or refusing the recovered lineage.
func TestBootstrapRecoversHotJournal(t *testing.T) {
	// interrupt copies a database and its journal in the middle of a large transaction.
	interrupt := func(t *testing.T, path, name string) string {
		t.Helper()
		conn := openFile(t, path)
		_, err := conn.Exec(`PRAGMA journal_mode=DELETE; CREATE TABLE filler(value BLOB); PRAGMA cache_size=5`)
		require.NoError(t, err)
		tx, err := conn.Begin()
		require.NoError(t, err)
		_, err = tx.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<2000)
			INSERT INTO filler SELECT randomblob(1000) FROM n`)
		require.NoError(t, err)
		dir := t.TempDir()
		for _, suffix := range []string{"", "-journal"} {
			data, err := os.ReadFile(path + suffix)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, name+suffix), data, 0o600))
		}
		require.NoError(t, tx.Rollback())
		require.NoError(t, conn.Close())
		readOnly, err := sql.Open("sqlite", sqliteURI(filepath.Join(dir, name))+"?mode=ro")
		require.NoError(t, err)
		defer readOnly.Close()
		_, err = schemaVersion(readOnly)
		var sqliteErr *sqlite3.Error
		require.True(t, errors.As(err, &sqliteErr), "%v", err)
		require.Equal(t, sqlitecodes.SQLITE_READONLY_ROLLBACK, sqliteErr.Code())
		return dir
	}
	t.Run("current", func(t *testing.T) {
		path, err := bootstrap(t.TempDir(), true)
		require.NoError(t, err)
		dir := interrupt(t, path, "tunetrail.db")
		upgraded := upgradeThroughBootstrap(t, dir)
		require.Zero(t, scalar(t, upgraded, `SELECT count(*) FROM filler`))
	})
	t.Run("development", func(t *testing.T) {
		path := developmentFixture(t, 33)
		dir := interrupt(t, path, "tunetrail.db")
		_, err := bootstrap(dir, true)
		require.ErrorIs(t, err, errDevelopmentSchema)
		recovered := openFile(t, filepath.Join(dir, "tunetrail.db"))
		require.Equal(t, []string{"string:committed"}, joinedRows(t, recovered, `SELECT value FROM payload`))
		require.Equal(t, []string{"int64:0"}, joinedRows(t, recovered, `SELECT count(*) FROM filler`))
		backups, err := filepath.Glob(filepath.Join(dir, "*.bak"))
		require.NoError(t, err)
		require.Empty(t, backups)
	})
}
