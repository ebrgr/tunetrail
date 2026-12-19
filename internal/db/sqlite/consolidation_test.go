package sqlite

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	migrations "github.com/ebrgr/tunetrail/db/migrations_sqlite"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// textRows renders a query result with the Go type of every cell.
func textRows(t testing.TB, conn *sql.DB, query string, args ...any) (columns []string, result [][]string) {
	t.Helper()
	rows, err := conn.Query(query, args...)
	require.NoError(t, err, query)
	defer rows.Close()
	columns, err = rows.Columns()
	require.NoError(t, err)
	for rows.Next() {
		cells := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range cells {
			targets[i] = &cells[i]
		}
		require.NoError(t, rows.Scan(targets...))
		line := make([]string, len(columns))
		for i, cell := range cells {
			line[i] = fmt.Sprintf("%T:%v", cell, cell)
		}
		result = append(result, line)
	}
	require.NoError(t, rows.Err())
	return columns, result
}

func joinedRows(t testing.TB, conn *sql.DB, query string, args ...any) []string {
	t.Helper()
	_, rows := textRows(t, conn, query, args...)
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = strings.Join(row, "|")
	}
	return lines
}

// consolidatedVersion is the embedded migration that replaced the development chain (ISSUE-195). Later
// migrations, such as 004 of ISSUE-270, change the schema on purpose and are tested on their own.
const consolidatedVersion = 3

// jumpState reads what the jump from Koito v2 must preserve, per profile and for the catalog.
func jumpState(t *testing.T, conn *sql.DB) map[string][]string {
	t.Helper()
	state := map[string][]string{}
	for name, query := range map[string]string{
		"listens": `SELECT profile_id,track_id,listened_at,user_id,client,origin,duration_played,export_sequence,rowid
			FROM listens ORDER BY profile_id,export_sequence`,
		"counts":          `SELECT profile_id,count(*),count(DISTINCT event_id) FROM listens GROUP BY profile_id ORDER BY profile_id`,
		"profiles":        `SELECT id,slug,display_name,avatar_image_id,avatar_icon,avatar_color,user_id,require_login,ingest_review FROM listening_profiles ORDER BY id`,
		"users":           `SELECT id,username,role,password,status FROM users ORDER BY id`,
		"api_keys":        `SELECT id,key,user_id,profile_id,created_at,label FROM api_keys ORDER BY id`,
		"sessions":        `SELECT * FROM sessions ORDER BY id`,
		"artists":         `SELECT * FROM artists ORDER BY id`,
		"artist_aliases":  `SELECT * FROM artist_aliases ORDER BY artist_id,alias`,
		"releases":        `SELECT * FROM releases ORDER BY id`,
		"release_aliases": `SELECT * FROM release_aliases ORDER BY release_id,alias`,
		"artist_releases": `SELECT * FROM artist_releases ORDER BY artist_id,release_id`,
		"tracks":          `SELECT * FROM tracks ORDER BY id`,
		"track_aliases":   `SELECT * FROM track_aliases ORDER BY track_id,alias`,
		"artist_tracks":   `SELECT * FROM artist_tracks ORDER BY artist_id,track_id`,
		"recordings":      `SELECT * FROM recordings ORDER BY id`,
		"occurrences":     `SELECT * FROM occurrences ORDER BY id`,
		"relays": `SELECT profile_id,url,token,generation,config_version,open_count,paused_until IS NULL,pause_class,
			awaiting_approval FROM relay_destinations ORDER BY profile_id`,
		"relay_allowlist": `SELECT * FROM relay_allowlist ORDER BY profile_id,host_port,cidr,origin`,
		"relay_binding":   `SELECT * FROM legacy_relay_binding`,
	} {
		state[name] = joinedRows(t, conn, query)
	}
	return state
}

// frozenManifest reads a checked-in oracle; tests never regenerate their own expectations.
func frozenManifest(t testing.TB, name string, target any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, target))
}

// TestFrozenMigrationFiles freezes both the complete embedded file set and the supported version.
func TestFrozenMigrationFiles(t *testing.T) {
	var want struct {
		Version int
		Files   map[string]string
	}
	frozenManifest(t, "frozen_migrations.json", &want)
	names, err := fs.Glob(migrations.Files, "*.sql")
	require.NoError(t, err)
	got := map[string]string{}
	for _, name := range names {
		data, err := migrations.Files.ReadFile(name)
		require.NoError(t, err)
		got[name] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	require.Equal(t, want.Files, got, "migration changes require explicit schema authorization")
	require.Equal(t, want.Version, currentSchemaVersion)
}

// frozenSchemaOf includes implicit indexes, creation order and all structural PRAGMAs, not page layout.
func frozenSchemaOf(t testing.TB, conn *sql.DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	_, objects := textRows(t, conn, `SELECT type,name,tbl_name,coalesce(sql,'') FROM sqlite_schema ORDER BY rowid`)
	for _, row := range objects {
		row[3] = normalizedDDL(row[3])
		out["objects"] = append(out["objects"], strings.Join(row, "|"))
		if row[0] != "string:table" {
			continue
		}
		name := strings.TrimPrefix(row[1], "string:")
		for _, pragma := range []string{"table_list", "table_xinfo", "foreign_key_list", "index_list"} {
			query := `SELECT * FROM pragma_` + pragma + `(?)`
			if pragma == "table_list" {
				query += ` WHERE schema='main'`
			}
			out[name+"/"+pragma] = joinedRows(t, conn, query, name)
		}
		_, indexes := textRows(t, conn, `SELECT name FROM pragma_index_list(?)`, name)
		for _, index := range indexes {
			key := strings.TrimPrefix(index[0], "string:")
			out[key+"/index_xinfo"] = joinedRows(t, conn, `SELECT * FROM pragma_index_xinfo(?)`, key)
		}
	}
	for _, pragma := range []string{"application_id", "user_version", "foreign_keys"} {
		out[pragma] = joinedRows(t, conn, `PRAGMA `+pragma)
	}
	out["history"] = joinedRows(t, conn, `SELECT version_id,is_applied FROM goose_db_version ORDER BY id`)
	require.NoError(t, checkIntegrity(conn))
	return out
}

// TestFrozenSchemaManifest compares fresh and Koito upgrade paths, including the authorized v8 awards tables, to an independent schema.
func TestFrozenSchemaManifest(t *testing.T) {
	var want map[string]map[string][]string
	frozenManifest(t, "frozen_schema.json", &want)
	require.Equal(t, []string{"3", "4", "5", "6", "7", "8"}, slices.Sorted(maps.Keys(want)))
	for version := int64(3); version <= currentSchemaVersion; version++ {
		for _, fromKoito := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/koito=%v", version, fromKoito), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "tunetrail.db")
				if fromKoito {
					path = koitoFixtures[1].build(t)
				}
				conn := openFile(t, path)
				provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.Files)
				require.NoError(t, err)
				_, err = provider.UpTo(t.Context(), version)
				require.NoError(t, err)
				require.NoError(t, conn.Close())
				conn = openFile(t, path)
				require.Equal(t, want[fmt.Sprint(version)], frozenSchemaOf(t, conn))
			})
		}
	}
}

// preservedKoitoData freezes every deterministic row, sequence and migration-history entry.
func preservedKoitoData(t testing.TB, conn *sql.DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	_, tables := textRows(t, conn, `SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name`)
	for _, table := range tables {
		name := strings.TrimPrefix(table[0], "string:")
		// Bootstrap receipts contain a source-file digest and a random backup basename, not migrated user data.
		if name == "tunetrail_migration" {
			continue
		}
		if name == "goose_db_version" {
			out[name] = joinedRows(t, conn, `SELECT version_id,is_applied FROM goose_db_version ORDER BY id`)
			continue
		}
		var withoutRowID bool
		require.NoError(t, conn.QueryRow(`SELECT wr FROM pragma_table_list(?) WHERE schema='main'`, name).Scan(&withoutRowID))
		query := fmt.Sprintf(`SELECT rowid,* FROM %q ORDER BY rowid`, name)
		if withoutRowID {
			query = fmt.Sprintf(`SELECT * FROM %q ORDER BY 1,2`, name)
		}
		columns, rows := textRows(t, conn, query)
		out[name] = []string{}
		for _, row := range rows {
			for i, col := range columns {
				if (name == "listens" && col == "event_id") || (name == "archive_identity" && col == "namespace") || (name == "listening_profiles" && col == "created_at") {
					row[i] = "volatile"
				}
			}
			out[name] = append(out[name], strings.Join(row, "|"))
		}
	}
	return out
}

// TestJumpFromKoitoV2PreservesData checks every row against fixed expectations and the untouched source.
func TestJumpFromKoitoV2PreservesData(t *testing.T) {
	var want map[string]map[string][]string
	frozenManifest(t, "frozen_koito_data.json", &want)
	require.Len(t, want, len(koitoFixtures))
	for _, fixture := range koitoFixtures {
		t.Run(fixture.name, func(t *testing.T) {
			source := fixture.build(t)
			before := openFile(t, source)
			perUser := joinedRows(t, before, `SELECT user_id,track_id,listened_at,client FROM listens ORDER BY user_id,rowid`)
			catalog := joinedRows(t, before, `SELECT id,musicbrainz_id,release_id,duration FROM tracks ORDER BY id`)
			require.NoError(t, before.Close())
			seen := map[string]bool{}
			for range 2 {
				began := time.Now().Add(-time.Second).Unix()
				path, err := bootstrap(filepath.Dir(cloneDatabase(t, source)), false)
				require.NoError(t, err)
				conn := openFile(t, path)
				require.NoError(t, checkDatabase(conn))
				require.Equal(t, want[fixture.name], preservedKoitoData(t, conn))
				require.Equal(t, perUser, joinedRows(t, conn, `SELECT p.user_id,l.track_id,l.listened_at,l.client FROM listens l JOIN listening_profiles p ON p.id=l.profile_id ORDER BY p.user_id,l.export_sequence`))
				require.Equal(t, catalog, joinedRows(t, conn, `SELECT id,musicbrainz_id,release_id,duration FROM tracks ORDER BY id`))
				_, ids := textRows(t, conn, `SELECT namespace FROM archive_identity UNION ALL SELECT event_id FROM listens`)
				for _, row := range ids {
					require.Regexp(t, `^string:[0-9a-f]{32}$`, row[0])
					require.False(t, seen[row[0]], "random identity repeated within or between migrations")
					seen[row[0]] = true
				}
				require.Empty(t, joinedRows(t, conn, `SELECT id FROM listening_profiles WHERE created_at<? OR created_at>?`, began, time.Now().Add(time.Second).Unix()))
				require.NoError(t, conn.Close())
			}
		})
	}
}
