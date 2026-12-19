package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	migrations "github.com/ebrgr/tunetrail/db/migrations_sqlite"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// openFile opens a database file the way the migrations run in production: one connection, foreign keys on.
func openFile(t testing.TB, path string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", sqliteURI(path)+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	return conn
}

// koitoFixture describes one synthetic Koito v2 database.
type koitoFixture struct {
	name            string
	users           int
	withoutIndexes  bool
	empty, noListen bool
}

var koitoFixtures = []koitoFixture{
	{name: "no accounts", empty: true},
	{name: "one user", users: 1},
	{name: "three users", users: 3},
	{name: "without upstream indexes", users: 3, withoutIndexes: true},
	{name: "no listens or keys", users: 1, noListen: true},
}

// build writes a Koito v2 database as koito.db in a new directory. The IDs have gaps and the listens are
// inserted out of key order with deleted rows, so renumbering, ordering or reuse mistakes become visible.
// Only embedded upstream migrations 001 and 002 build this source; no archived chain is needed.
func (f koitoFixture) build(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "koito.db")
	conn := openFile(t, path)
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.Files)
	require.NoError(t, err)
	_, err = provider.UpTo(t.Context(), 2)
	require.NoError(t, err)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := conn.Exec(query, args...)
		require.NoError(t, err, query)
	}
	if !f.empty {
		userIDs := []int{4, 9, 12}[:f.users]
		for i, id := range userIDs {
			role := "user"
			if i == 0 {
				role = "admin"
			}
			exec(`INSERT INTO users(id,username,role,password) VALUES(?,?,?,x'01ff')`, id, []string{"first", "Second.User", "user-4"}[i], role)
		}
		exec(`INSERT INTO artists(id,musicbrainz_id,image,image_source) VALUES(3,'11111111-1111-4111-8111-111111111111','a.webp','user'),(8,NULL,NULL,NULL),(20,NULL,NULL,NULL)`)
		exec(`INSERT INTO artist_aliases VALUES(3,'Artist','User',1),(3,'Alias','Navidrome',0),(8,'Guest','User',1),(20,'Unused','User',1)`)
		exec(`INSERT INTO releases(id,musicbrainz_id,image,image_source,various_artists) VALUES(2,'22222222-2222-4222-8222-222222222222','r.webp','user',0),(6,NULL,NULL,NULL,1)`)
		exec(`INSERT INTO release_aliases VALUES(2,'Album','User',1),(6,'Compilation','User',1)`)
		exec(`INSERT INTO artist_releases VALUES(3,2,1),(8,6,0),(20,6,1)`)
		// Track IDs leave gaps: each one becomes the occurrence ID, and the recordings are numbered densely.
		exec(`INSERT INTO tracks(id,musicbrainz_id,release_id,duration) VALUES
			(41,'33333333-3333-4333-8333-333333333333',2,180),(5,NULL,2,0),(17,'44444444-4444-4444-8444-444444444444',6,200),(23,NULL,6,90)`)
		exec(`INSERT INTO track_aliases VALUES(41,'Last','User',1),(5,'First','User',1),(17,'Middle','User',1),(23,'Other','User',1),(5,'Segundo','Last.fm',0)`)
		exec(`INSERT INTO artist_tracks VALUES(3,41,1),(3,5,1),(8,17,0),(20,17,1),(8,23,1)`)
		exec(`INSERT INTO sessions VALUES('session-a',?,100,200,1)`, userIDs[0])
		if !f.noListen {
			// The highest key is deleted: the v2 table has no sequence, so the remaining maximum counts.
			exec(`INSERT INTO api_keys(id,key,user_id,created_at,label) VALUES(7,'fictional-key-a',?,1600000000,'Player'),
				(2,'fictional-key-b',?,1600000001,''),(30,'fictional-key-c',?,1600000002,'Gone')`, userIDs[0], userIDs[len(userIDs)-1], userIDs[0])
			exec(`DELETE FROM api_keys WHERE id=30`)
			for n := range 60 {
				track := []int{41, 5, 17, 23}[n%4]
				// Times run backwards and repeat, and every user shares some of them.
				exec(`INSERT INTO listens(track_id,listened_at,user_id,client) VALUES(?,?,?,?)`,
					track, 1700000000-int64(n/3)*100, userIDs[(n/2)%len(userIDs)], []string{"", "player", "other player"}[n%3])
			}
			exec(`DELETE FROM listens WHERE rowid IN (1,2,13,14,60)`)
		}
	}
	if f.withoutIndexes {
		exec(`DROP INDEX idx_artist_aliases_artist_id`)
		exec(`DROP INDEX idx_listens_track_id_listened_at`)
	}
	require.NoError(t, conn.Close())
	return path
}

// cloneDatabase copies a closed database file into a new directory under the same name.
func cloneDatabase(t testing.TB, source string) string {
	t.Helper()
	data, err := os.ReadFile(source)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), filepath.Base(source))
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

// normalizedDDL collapses white space only, as the layout validation of the server does. Comments and
// quoted names stored with an object count as part of its text.
func normalizedDDL(ddl string) string { return strings.Join(strings.Fields(ddl), " ") }
