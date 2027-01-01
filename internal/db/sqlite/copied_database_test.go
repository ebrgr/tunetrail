package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// copiedTemplate holds the bytes of one file database at the current schema, built on first use.
var copiedTemplate struct {
	sync.Mutex
	data []byte
}

// copiedDB gives the test its own file database without running the migrations again. The file is
// deleted with the test, so its commits do not wait for the disk. Tests about migrations, startup,
// durability, locks or recovery, and those that measure writes, must use migrationDB or bootstrap instead.
func copiedDB(t *testing.T) (*Sqlite, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "koito.db")
	require.NoError(t, os.WriteFile(path, templateBytes(t), 0o600))
	conn, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(ON)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(OFF)")
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	// The migration draws a random identity for each database, so every copy draws its own.
	_, err = conn.Exec(`UPDATE archive_identity SET namespace=lower(hex(randomblob(16)))`)
	require.NoError(t, err)
	return &Sqlite{db: conn}, path
}

// templateBytes migrates one database the real way and returns the content of its closed file.
func templateBytes(t *testing.T) []byte {
	t.Helper()
	copiedTemplate.Lock()
	defer copiedTemplate.Unlock()
	if copiedTemplate.data == nil {
		s, _, path := migrationDB(t, currentSchemaVersion)
		// Closing the only connection moves the whole WAL into the database file.
		require.NoError(t, s.db.Close())
		require.NoFileExists(t, path+"-wal")
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		copiedTemplate.data = data
	}
	return copiedTemplate.data
}

// TestCopiedDatabaseMatchesMigrations compares the copies with a file migrated from zero.
func TestCopiedDatabaseMatchesMigrations(t *testing.T) {
	migrated, _, _ := migrationDB(t, currentSchemaVersion)
	wantSchema, want := memorySnapshot(t, migrated.db)
	first, _ := copiedDB(t)
	second, _ := copiedDB(t)
	_, other := memorySnapshot(t, second.db)
	schema, values := memorySnapshot(t, first.db)
	require.Equal(t, wantSchema, schema)
	require.Len(t, values, len(want))
	require.Equal(t, perDatabaseColumns, differingColumns(want, values))
	require.Equal(t, perDatabaseColumns, differingColumns(values, other))
	require.NoError(t, checkDatabase(first.db))
	for _, pragma := range []string{"journal_mode", "foreign_keys", "busy_timeout", "page_size"} {
		require.Equal(t, scalarStr(t, migrated, "PRAGMA "+pragma), scalarStr(t, first, "PRAGMA "+pragma), pragma)
	}
	execSQL(t, first, `INSERT INTO artists(id) VALUES(77)`)
	require.Zero(t, scalar(t, second, `SELECT count(*) FROM artists`))
}
