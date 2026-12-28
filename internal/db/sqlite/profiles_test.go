package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"

	migrations "github.com/ebrgr/tunetrail/db/migrations_sqlite"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// migrationDB opens a database file at Koito v2 or at the current schema. The development versions between
// them no longer exist (ISSUE-195), so asking for any other one fails the test instead of silently
// building the current schema.
func migrationDB(t *testing.T, version int64) (*Sqlite, *goose.Provider, string) {
	t.Helper()
	if version != 2 && (version < consolidatedVersion || version > currentSchemaVersion) {
		t.Fatalf("schema %d is neither Koito v2 nor the current schema", version)
	}
	filename := filepath.Join(t.TempDir(), "koito.db")
	// Match the production DSN (sqlite.go): without busy_timeout a second connection fails
	// BEGIN IMMEDIATE at once with SQLITE_BUSY instead of waiting, which made tests that run
	// concurrent workers (TestOccurrenceResolverAB) flaky on slow 2-vCPU CI runners.
	conn, err := sql.Open("sqlite", filename+"?_pragma=foreign_keys(ON)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.Files)
	require.NoError(t, err)
	_, err = provider.UpTo(context.Background(), version)
	require.NoError(t, err)
	return &Sqlite{db: conn}, provider, filename
}

// upgradeToCurrent finishes a populated Koito v2 fixture the way bootstrap does.
func upgradeToCurrent(t *testing.T, s *Sqlite) {
	t.Helper()
	// The goose settings are package globals, shared with the in-memory databases.
	memoryMu.Lock()
	defer memoryMu.Unlock()
	require.NoError(t, migrateDatabase(s.db))
}

func execSQL(t *testing.T, s *Sqlite, query string, args ...any) {
	t.Helper()
	_, err := s.db.Exec(query, args...)
	require.NoError(t, err)
}

func scalar(t *testing.T, s *Sqlite, query string, args ...any) int {
	t.Helper()
	var value int
	require.NoError(t, s.db.QueryRow(query, args...).Scan(&value))
	return value
}

func seedMusic(t *testing.T, s *Sqlite) {
	t.Helper()
	execSQL(t, s, `INSERT INTO artists (id) VALUES (1)`)
	execSQL(t, s, `INSERT INTO artist_aliases VALUES (1,'Artist','User',1)`)
	execSQL(t, s, `INSERT INTO releases (id) VALUES (1)`)
	execSQL(t, s, `INSERT INTO artist_releases VALUES (1,1,1)`)
	execSQL(t, s, `INSERT INTO tracks (id,release_id,duration) VALUES (1,1,180)`)
}

func TestProfileMigrationPreservesLegacyDataAndBackup(t *testing.T) {
	ctx := context.Background()
	s, p, filename := migrationDB(t, 2)
	execSQL(t, s, `INSERT INTO users (id,username,password,role) VALUES (7,'everton',X'1234','admin')`)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO api_keys VALUES (11,'preserved-token',7,123,'Navidrome')`)
	execSQL(t, s, `INSERT INTO listens VALUES (1,1700000000,7,'client')`)
	execSQL(t, s, `INSERT INTO sessions VALUES ('session',7,100,200,1)`)
	backup, err := backupBeforeProfiles(ctx, s.db, filename)
	require.NoError(t, err)
	require.NotEmpty(t, backup)
	info, err := os.Stat(backup)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	snapshot, err := sql.Open("sqlite", "file:"+backup+"?mode=ro")
	require.NoError(t, err)
	defer snapshot.Close()
	var count int
	require.NoError(t, snapshot.QueryRow(`SELECT COUNT(*) FROM listens`).Scan(&count))
	require.Equal(t, 1, count) // Committed data was still in the source WAL.
	require.NoError(t, snapshot.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='listening_profiles'`).Scan(&count))
	require.Zero(t, count)

	upgradeToCurrent(t, s)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles WHERE id=7 AND slug='default' AND display_name='everton' AND created_at>0 AND user_id=7`))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM api_keys WHERE id=11 AND key='preserved-token' AND user_id=7 AND profile_id=7 AND created_at=123 AND label='Navidrome'`))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listens WHERE profile_id=7 AND track_id=1 AND listened_at=1700000000 AND user_id=7 AND client='client'`))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM users WHERE id=7 AND username='everton' AND password=X'1234' AND role='admin' AND status='active'`))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM sessions WHERE id='session' AND user_id=7 AND persistent=1`))
	assertForeignKeys(t, s)
	backup, err = backupBeforeProfiles(ctx, s.db, filename)
	require.NoError(t, err)
	require.Empty(t, backup)
	upgradeToCurrent(t, s)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles`))
	_, err = p.Down(ctx)
	require.Error(t, err, "downgrade must not silently discard data")
	require.Contains(t, err.Error(), "restore_verified_backup")
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listens`))
	require.Equal(t, currentSchemaVersion, scalar(t, s, `SELECT max(version_id) FROM goose_db_version`))
}

func TestProfileMigrationMultipleUsers(t *testing.T) {
	s, _, _ := migrationDB(t, 2)
	seedMusic(t, s)
	for i, name := range []string{"admin", "a_b", "a.b", "user-1"} {
		id := i + 1
		execSQL(t, s, `INSERT INTO users (id,username,password) VALUES (?,?,X'1234')`, id, name)
		execSQL(t, s, `INSERT INTO listens VALUES (1,?,?,'legacy')`, 1700000000+id, id)
		execSQL(t, s, `INSERT INTO api_keys (key,user_id,created_at) VALUES (?,?,123)`, name, id)
	}
	upgradeToCurrent(t, s)
	require.Equal(t, 4, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles`))
	require.Equal(t, 4, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles WHERE slug='user-' || id AND user_id=id`))
	require.Equal(t, 4, scalar(t, s, `SELECT COUNT(*) FROM listens l JOIN listening_profiles p ON p.user_id=l.user_id AND p.id=l.profile_id`))
	require.Equal(t, 4, scalar(t, s, `SELECT COUNT(*) FROM api_keys k JOIN listening_profiles p ON p.user_id=k.user_id AND p.id=k.profile_id`))
	assertForeignKeys(t, s)
}

func TestProfilesFreshDatabaseAndWriteCompatibility(t *testing.T) {
	ctx := context.Background()
	s, _, filename := migrationDB(t, currentSchemaVersion)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles`))
	_, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "admin", Password: "testpassword"})
	require.NoError(t, err)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles WHERE slug='default'`))
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "second", Password: "testpassword"})
	require.NoError(t, err)
	seedMusic(t, s)
	ts := time.Unix(1700000000, 0)
	for _, userID := range []int32{1, 2} {
		execSQL(t, s, `INSERT INTO listens(track_id,user_id,profile_id,listened_at)
			SELECT 1,?,id,? FROM listening_profiles WHERE user_id=? ON CONFLICT DO NOTHING`, userID, ts.Unix(), userID)
	}
	require.Equal(t, 2, scalar(t, s, `SELECT COUNT(*) FROM listens`))
	for _, opts := range []db.SaveApiKeyOpts{
		{Key: "invalid-user", UserID: 999}, {Key: "missing-owner"}, {Key: "wrong-owner", UserID: 1, ProfileID: 2},
	} {
		_, err := s.SaveApiKey(ctx, opts)
		require.Error(t, err)
	}
	_, err = s.db.Exec(`INSERT INTO listens(track_id,profile_id,listened_at) VALUES(999,1,?)`, ts.Unix())
	require.Error(t, err)
	key, err := s.SaveApiKey(ctx, db.SaveApiKeyOpts{Key: "first", UserID: 1, Label: "phone"})
	require.NoError(t, err)
	require.EqualValues(t, 1, key.ProfileID)
	keys, err := s.GetApiKeysByProfileID(ctx, 1)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.EqualValues(t, 1, keys[0].ProfileID)
	_, err = s.SaveApiKey(ctx, db.SaveApiKeyOpts{Key: "second", ProfileID: 1})
	require.NoError(t, err)
	_, err = s.SaveApiKey(ctx, db.SaveApiKeyOpts{Key: "other-profile", UserID: 2})
	require.NoError(t, err)
	require.Equal(t, 2, scalar(t, s, `SELECT COUNT(*) FROM api_keys WHERE profile_id=1`))
	_, err = s.db.Exec(`INSERT INTO listens(track_id,profile_id,listened_at) VALUES(1,999,?)`, ts.Unix())
	require.Error(t, err)

	// Public identities have pending accounts without a usable password.
	testfixtures.Profile(t, s, 10, "independent", "Independent", 123)
	execSQL(t, s, `INSERT INTO listens(track_id,profile_id,listened_at) VALUES(1,10,?)`, ts.Unix())
	_, err = s.SaveApiKey(ctx, db.SaveApiKeyOpts{Key: "independent", ProfileID: 10})
	require.NoError(t, err)
	execSQL(t, s, `DELETE FROM api_keys WHERE key='independent'`)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listens WHERE profile_id=10`))
	_, err = s.db.Exec(`DELETE FROM users WHERE id=1`)
	require.Error(t, err)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listens WHERE profile_id=1`))
	require.Equal(t, 2, scalar(t, s, `SELECT COUNT(*) FROM api_keys WHERE profile_id=1`))
	execSQL(t, s, `DELETE FROM listening_profiles WHERE id=2`)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM listens WHERE profile_id=2`))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM api_keys WHERE profile_id=2`))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM tracks`))
	require.Equal(t, 2, scalar(t, s, `SELECT COUNT(*) FROM listens`))
	assertForeignKeys(t, s)
	backup, err := backupBeforeProfiles(ctx, s.db, filename)
	require.NoError(t, err)
	require.Empty(t, backup)
}

func TestProfileSchemaRejectsInvalidSlugsAndUnscopedWrites(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	execSQL(t, s, `INSERT INTO users(id,username,password,status) VALUES(1,'one',X'','pending'),(2,'two',X'','pending')`)
	const insert = `INSERT INTO listening_profiles (user_id,slug,display_name,created_at) VALUES (1,?,'Name',123)`
	for _, slug := range []string{"", "admin", "apis", "image", "public", "rewind", "A", "a_b", "a.b", "-name", "name-"} {
		_, err := s.db.Exec(insert, slug)
		require.ErrorContains(t, err, "CHECK constraint failed", "invalid or reserved slug: %q", slug)
	}
	execSQL(t, s, insert, "everton-berger")
	_, err := s.db.Exec(`INSERT INTO listening_profiles (user_id,slug,display_name,created_at) VALUES (2,'everton-berger','Duplicate',123)`)
	require.ErrorContains(t, err, "UNIQUE constraint failed")
	_, err = s.db.Exec(`INSERT INTO api_keys (key,created_at) VALUES ('unscoped',123)`)
	require.ErrorContains(t, err, "NOT NULL constraint failed")
	seedMusic(t, s)
	_, err = s.db.Exec(`INSERT INTO listens (track_id,listened_at) VALUES (1,123)`)
	require.ErrorContains(t, err, "NOT NULL constraint failed")
}

func TestBackupFailureLeavesVersionTwoUntouched(t *testing.T) {
	s, p, filename := migrationDB(t, 2)
	_, err := backupBeforeProfiles(context.Background(), s.db, filepath.Join(filename, "missing.db"))
	require.Error(t, err)
	version, err := p.GetDBVersion(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 2, version)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM sqlite_master WHERE name='listening_profiles'`))
}

func TestProfileMigrationRollsBackInvalidLegacyData(t *testing.T) {
	for _, orphan := range []string{
		`INSERT INTO api_keys (key,user_id,created_at) VALUES ('orphan',999,123)`,
		`INSERT INTO listens (track_id,listened_at,user_id) VALUES (1,123,999)`,
	} {
		s, p, _ := migrationDB(t, 2)
		seedMusic(t, s)
		execSQL(t, s, `PRAGMA foreign_keys=OFF`)
		execSQL(t, s, orphan)
		execSQL(t, s, `PRAGMA foreign_keys=ON`)
		schema := `SELECT type,name,sql FROM sqlite_schema ORDER BY type,name`
		before := queryDigest(t, s.db, schema)
		_, err := p.Up(context.Background())
		require.ErrorContains(t, err, "NOT NULL constraint failed", orphan)
		require.Equal(t, 1, scalar(t, s, `SELECT (SELECT COUNT(*) FROM api_keys)+(SELECT COUNT(*) FROM listens)`))
		require.Equal(t, before, queryDigest(t, s.db, schema))
		require.Zero(t, scalar(t, s, `PRAGMA application_id`))
		version, err := p.GetDBVersion(context.Background())
		require.NoError(t, err)
		require.EqualValues(t, 2, version)
	}
}

func assertForeignKeys(t *testing.T, s *Sqlite) {
	t.Helper()
	rows, err := s.db.Query(`PRAGMA foreign_key_check`)
	require.NoError(t, err)
	defer rows.Close()
	require.False(t, rows.Next(), "database must have no dangling references")
	require.NoError(t, rows.Err())
}

// Opt-in acceptance test. The source is opened read-only; only its snapshot is migrated.
func TestProfileMigrationExampleCopy(t *testing.T) {
	filename := os.Getenv("KOITO_MIGRATION_TEST_DB")
	if filename == "" {
		t.Skip("set KOITO_MIGRATION_TEST_DB to test a read-only snapshot of an example DB")
	}
	source, err := sql.Open("sqlite", "file:"+filename+"?mode=ro")
	require.NoError(t, err)
	defer source.Close()
	copyPath := filepath.Join(t.TempDir(), "example.db")
	_, err = source.Exec(`VACUUM INTO ?`, copyPath)
	require.NoError(t, err)
	copyDB, err := sql.Open("sqlite", copyPath+"?_pragma=foreign_keys(ON)")
	require.NoError(t, err)
	defer copyDB.Close()
	copyDB.SetMaxOpenConns(1)
	s := &Sqlite{db: copyDB}
	queries := []string{
		`SELECT id,username,role,password FROM users ORDER BY id`,
		`SELECT id,key,user_id,created_at,label FROM api_keys ORDER BY id`,
		`SELECT track_id,listened_at,user_id,client FROM listens ORDER BY track_id,listened_at`,
		`SELECT * FROM sessions ORDER BY id`,
		`SELECT * FROM artists ORDER BY id`,
		`SELECT * FROM releases ORDER BY id`,
		`SELECT * FROM tracks ORDER BY id`,
	}
	digests := make([][32]byte, len(queries))
	for i, query := range queries {
		digests[i] = queryDigest(t, copyDB, query)
	}
	versionBefore := scalar(t, s, `SELECT MAX(version_id) FROM goose_db_version WHERE is_applied=1`)
	backup, err := backupBeforeProfiles(context.Background(), copyDB, copyPath)
	require.NoError(t, err)
	require.Equal(t, 2, versionBefore, "only a Koito v2 database upgrades")
	require.NotEmpty(t, backup)
	upgradeToCurrent(t, s)
	for i, query := range queries {
		require.Equal(t, digests[i], queryDigest(t, copyDB, query), "legacy data changed: %s", query)
	}
	assertForeignKeys(t, s)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM listens l LEFT JOIN listening_profiles p ON p.id=l.profile_id WHERE p.id IS NULL`))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM api_keys k LEFT JOIN listening_profiles p ON p.id=k.profile_id WHERE p.id IS NULL`))
	versionAfter := scalar(t, s, `SELECT MAX(version_id) FROM goose_db_version WHERE is_applied=1`)
	t.Logf("Snapshot migrated to v%d: %d profiles, %d listens, %d keys; legacy data digests unchanged", versionAfter, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles`), scalar(t, s, `SELECT COUNT(*) FROM listens`), scalar(t, s, `SELECT COUNT(*) FROM api_keys`))
}

func queryDigest(t *testing.T, conn *sql.DB, query string) [32]byte {
	t.Helper()
	rows, err := conn.Query(query)
	require.NoError(t, err)
	defer rows.Close()
	columns, err := rows.Columns()
	require.NoError(t, err)
	hash := sha256.New()
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		require.NoError(t, rows.Scan(pointers...))
		fmt.Fprintf(hash, "%#v\n", values) //nolint:errcheck // a hash write never fails
	}
	require.NoError(t, rows.Err())
	var result [32]byte
	copy(result[:], hash.Sum(nil))
	return result
}

func TestProfileKeysCannotMoveAndRelayDoesNotReassign(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	ctx := context.Background()
	_, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "admin", Password: "testpassword", Role: "admin"})
	require.NoError(t, err)
	require.NoError(t, s.SetProfileRelay(ctx, 1, "https://relay.test", "fictional-token"))
	renamed := "renamed"
	require.NoError(t, s.UpdateListeningProfile(ctx, 1, "Renamed", &renamed, nil))
	url, token, err := s.GetProfileRelay(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"https://relay.test", "fictional-token"}, []string{url, token})
	testfixtures.Profile(t, s, 2, "other", "Other", 123)
	_, err = s.SaveApiKey(ctx, db.SaveApiKeyOpts{Key: "fixed-profile", ProfileID: 1})
	require.NoError(t, err)
	_, err = s.db.Exec(`UPDATE api_keys SET profile_id=2 WHERE key='fixed-profile'`)
	require.Error(t, err)
	// Deleting the profile that owns a relay never hands it to another one.
	execSQL(t, s, `UPDATE users SET role='admin',status='active',password=X'00' WHERE id=2`)
	require.NoError(t, s.DeleteListeningProfile(ctx, 1, "Renamed", 0))
	url, _, err = s.GetProfileRelay(ctx, 2)
	require.NoError(t, err)
	require.Empty(t, url)
	assertForeignKeys(t, s)
}

func TestMergeTracksPreservesProfilesAtSameTimestamp(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	ctx := context.Background()
	testfixtures.Profile(t, s, 1, "one", "One", 1)
	testfixtures.Profile(t, s, 2, "two", "Two", 1)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO tracks(id,release_id,duration) VALUES (2,1,180)`)
	execSQL(t, s, `INSERT INTO artist_tracks(artist_id,track_id) VALUES (1,1),(1,2)`)
	ts := time.Unix(1700000000, 0)
	for _, pair := range [][2]int32{{1, 1}, {1, 2}, {2, 2}} {
		_, err := s.SaveManualListen(ctx, db.SaveListenOpts{ProfileID: pair[0], TrackID: pair[1], Time: ts})
		require.NoError(t, err)
	}
	require.NoError(t, s.MergeTracks(ctx, 1, 2))
	require.Equal(t, 2, scalar(t, s, `SELECT COUNT(*) FROM listens WHERE track_id=2`))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listens WHERE track_id=1`))
	require.Error(t, s.MergeTracks(ctx, 2, 2))
	require.Equal(t, 3, scalar(t, s, `SELECT COUNT(*) FROM listens`))
	assertForeignKeys(t, s)
}

func TestProfileExportPaginationDoesNotSkipSameTimestamp(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "listener", "Listener", 1)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO tracks(id,release_id,duration) VALUES (2,1,180)`)
	execSQL(t, s, `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<1000)
       INSERT INTO listens(profile_id,track_id,listened_at)
       SELECT 1,CASE WHEN n=1 THEN 2 ELSE 1 END,1700000000+n FROM seq`)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES (1,2,1700001000)`)
	var out bytes.Buffer
	require.NoError(t, export.ExportData(context.Background(), &models.ListeningProfile{ID: 1, DisplayName: "Listener"}, s, &out))
	var result export.KoitoExport
	require.NoError(t, json.Unmarshal(out.Bytes(), &result))
	require.Len(t, result.Listens, 1001)
	events := map[string]bool{}
	for _, item := range result.Listens {
		require.False(t, events[item.Identity.EventID])
		events[item.Identity.EventID] = true
	}
}

// TestConsolidatedProfileMigrationRollsBackLateFailure preserves v2 on failure and retries through the latest schema.
func TestConsolidatedProfileMigrationRollsBackLateFailure(t *testing.T) {
	s, p, _ := migrationDB(t, 2)
	ctx := context.Background()
	execSQL(t, s, `INSERT INTO users(id,username,password,role) VALUES(1,'legacy-admin',X'1234','admin')`)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO api_keys(key,user_id,created_at) VALUES('legacy-token',1,123)`)
	execSQL(t, s, `INSERT INTO listens(track_id,listened_at,user_id) VALUES(1,1700000000,1)`)
	// A conflict with the last table of the migration must roll back every rebuild before it.
	execSQL(t, s, `CREATE TABLE identity_absences(conflict TEXT)`)
	_, err := p.Up(ctx)
	require.ErrorContains(t, err, "identity_absences")
	version, err := p.GetDBVersion(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, version)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM sqlite_master WHERE name IN ('listening_profiles','api_keys_v2','listens_v2')`))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM api_keys WHERE key='legacy-token' AND user_id=1`))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listens WHERE user_id=1 AND listened_at=1700000000`))
	// Retrying after removing the conflict applies the entire upgrade only once.
	execSQL(t, s, `DROP TABLE identity_absences`)
	upgradeToCurrent(t, s)
	version, err = p.GetDBVersion(ctx)
	require.NoError(t, err)
	require.EqualValues(t, currentSchemaVersion, version)
	require.NoError(t, s.SetProfileRelay(ctx, 1, "https://relay.test", "relay-token"))
	url, token, err := s.GetProfileRelay(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "https://relay.test", url)
	require.Equal(t, "relay-token", token)
	_, err = s.db.Exec(`UPDATE api_keys SET profile_id=2 WHERE key='legacy-token'`)
	require.ErrorContains(t, err, "API keys cannot be transferred")
	assertForeignKeys(t, s)
}
