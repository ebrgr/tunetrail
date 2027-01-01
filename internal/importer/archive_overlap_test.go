package importer_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	migrations "github.com/ebrgr/tunetrail/db/migrations_sqlite"
	"github.com/ebrgr/tunetrail/engine"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// The synthetic history has the proportions of the case measured for ISSUE-252: 187 listens of
// 151 tracks, of which the destination already has the first 72 listens and their catalog.
const (
	allListens, sharedListens = 187, 72
	allTracks, sharedTracks   = 151, 76
	allReleases, allArtists   = 31, 13
)

// listenedTrack gives the track of listen n. The shared listens use tracks 1 to 72; the following
// ones reach every other track, including the four the destination holds without a listen, and the
// rest come back to tracks on both sides at new instants.
func listenedTrack(n int) int {
	const added = allTracks - sharedTracks
	switch {
	case n < sharedListens:
		return 1 + n
	case n < sharedListens+added:
		return sharedTracks + 1 + n - sharedListens
	case n < sharedListens+added+(sharedTracks-sharedListens):
		return sharedListens + 1 + n - sharedListens - added
	default:
		return 1 + (n*7)%allTracks
	}
}

// writeKoitoV2 creates a Koito schema 2 database. The offset keeps the two catalogs numbered apart,
// so nothing can be matched by ID.
func writeKoitoV2(t *testing.T, dir string, offset, tracks, listens int) {
	t.Helper()
	conn, err := sql.Open("sqlite", filepath.Join(dir, "koito.db")+"?_pragma=foreign_keys(ON)")
	require.NoError(t, err)
	defer conn.Close()
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.Files)
	require.NoError(t, err)
	_, err = provider.UpTo(t.Context(), 2)
	require.NoError(t, err)
	exec := func(query string, args ...any) {
		_, err := conn.Exec(query, args...)
		require.NoError(t, err, query)
	}
	exec(`INSERT INTO users(id,username,password,role) VALUES(1,'owner',X'1234','admin')`)
	artist := func(n int) int { return offset + 1 + n%(allArtists-1) }
	guest := offset + allArtists
	seenArtists := map[int]bool{}
	seenReleases := map[int]bool{}
	addArtist := func(id int) {
		if !seenArtists[id] {
			seenArtists[id] = true
			exec(`INSERT INTO artists(id) VALUES(?)`, id)
			exec(`INSERT INTO artist_aliases VALUES(?,?,'Canonical',1)`, id, fmt.Sprintf("Artist %02d", id-offset))
		}
	}
	for n := 1; n <= tracks; n++ {
		// Five tracks per album, all by the same artist; one track in nine has a guest.
		album := (n - 1) / 5
		release, id := offset+1+album, offset+n
		addArtist(artist(album))
		if !seenReleases[release] {
			seenReleases[release] = true
			exec(`INSERT INTO releases(id) VALUES(?)`, release)
			exec(`INSERT INTO release_aliases VALUES(?,?,'Canonical',1)`, release, fmt.Sprintf("Album %02d", album))
			exec(`INSERT INTO artist_releases VALUES(?,?,1)`, artist(album), release)
		}
		exec(`INSERT INTO tracks(id,release_id,duration) VALUES(?,?,180)`, id, release)
		exec(`INSERT INTO track_aliases VALUES(?,?,'Canonical',1)`, id, fmt.Sprintf("Track %03d", n))
		exec(`INSERT INTO artist_tracks VALUES(?,?,1)`, artist(album), id)
		if n%9 == 0 {
			addArtist(guest)
			exec(`INSERT INTO artist_tracks VALUES(?,?,0)`, guest, id)
		}
	}
	for n := range listens {
		exec(`INSERT INTO listens(track_id,listened_at,user_id,client) VALUES(?,?,1,'player')`, offset+listenedTrack(n), 1700000000+n*600)
	}
}

// history renders what a user sees of each listen, independent of any identifier.
func history(t *testing.T, store *sqlite.Sqlite) ([]string, []byte) {
	t.Helper()
	profile, err := store.GetListeningProfileByID(t.Context(), 1)
	require.NoError(t, err)
	var archive bytes.Buffer
	require.NoError(t, export.ExportData(t.Context(), profile, store, &archive))
	var doc export.KoitoExport
	require.NoError(t, json.Unmarshal(archive.Bytes(), &doc))
	var lines []string
	for _, l := range doc.Listens {
		var artists []string
		for _, a := range l.Artists {
			artists = append(artists, a.Aliases[0].Alias)
		}
		slices.Sort(artists)
		lines = append(lines, fmt.Sprintf("%d|%s|%s|%s", l.ListenedAt.Unix(), l.Track.Aliases[0].Alias, l.Album.Aliases[0].Alias, strings.Join(artists, "+")))
	}
	slices.Sort(lines)
	return lines, archive.Bytes()
}

func count(t *testing.T, dir, table string) (value int) {
	t.Helper()
	conn, err := sql.Open("sqlite", filepath.Join(dir, "tunetrail.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.QueryRow(`SELECT count(*) FROM `+table).Scan(&value))
	return value
}

// TestArchiveOverUpgradedKoito restores a full history over an upgraded Koito v2 database that has
// part of it, through the admin upload and through the profile import folder (ISSUE-252).
func TestArchiveOverUpgradedKoito(t *testing.T) {
	// The package TestMain already loaded the process-wide configuration; the
	// fixture lives in the shared config directory (ISSUE-245).
	dir := cfg.ConfigDir()
	clear := func() {
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		for _, entry := range entries {
			require.NoError(t, os.RemoveAll(filepath.Join(dir, entry.Name())))
		}
	}
	// open upgrades the Koito file in place, the way a server start does.
	open := func(offset, tracks, listens int) *sqlite.Sqlite {
		clear()
		writeKoitoV2(t, dir, offset, tracks, listens)
		store, err := sqlite.New()
		require.NoError(t, err)
		t.Cleanup(func() { store.Close(context.Background()) })
		return store
	}
	source := open(1000, allTracks, allListens)
	want, archive := history(t, source)
	require.Len(t, want, allListens)
	source.Close(t.Context())
	require.LessOrEqual(t, int64(len(archive)), int64(32<<20))
	file := filepath.Join(t.TempDir(), "history.json")
	require.NoError(t, os.WriteFile(file, archive, 0600))

	upload := func(store *sqlite.Sqlite) importer.Result {
		result, err := imports.Upload(t.Context(), store, &mbz.MbzErrorCaller{}, 1, "tunetrail", file)
		require.NoError(t, err)
		return result
	}
	folder := func(store *sqlite.Sqlite) {
		target := filepath.Join(dir, "import", "1", "history-tunetrail.json")
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0700))
		require.NoError(t, os.WriteFile(target, archive, 0600))
		engine.RunImporter(logger.Get(), store, &mbz.MbzErrorCaller{}, imports)
		// A finished file leaves the queue; a failed one would stay.
		require.NoFileExists(t, target)
	}
	check := func(t *testing.T, store *sqlite.Sqlite) {
		got, _ := history(t, store)
		require.Equal(t, want, got)
		require.Equal(t, allTracks, count(t, dir, "occurrences"))
		require.Equal(t, allTracks, count(t, dir, "tracks"))
		require.Equal(t, allTracks, count(t, dir, "recordings"))
		require.Equal(t, allReleases, count(t, dir, "releases"))
		require.Equal(t, allArtists, count(t, dir, "artists"))
		require.Equal(t, allListens-sharedListens, count(t, dir, "archive_events"))
	}
	partial := func() *sqlite.Sqlite {
		store := open(0, sharedTracks, sharedListens)
		require.Equal(t, sharedTracks, count(t, dir, "tracks"))
		return store
	}

	t.Run("upload", func(t *testing.T) {
		store := partial()
		result := upload(store)
		require.Equal(t, importer.Result{Processed: allListens, Imported: allListens - sharedListens, Duplicates: sharedListens}, result)
		check(t, store)
		result = upload(store)
		require.Equal(t, importer.Result{Processed: allListens, Duplicates: allListens}, result)
		check(t, store)
		folder(store)
		check(t, store)
	})
	t.Run("folder", func(t *testing.T) {
		store := partial()
		started := time.Now()
		folder(store)
		t.Logf("restored %d listens over %d in %s", allListens, sharedListens, time.Since(started))
		check(t, store)
		folder(store)
		check(t, store)
	})
	t.Run("profile owner", func(t *testing.T) {
		store := partial()
		staged := filepath.Join(t.TempDir(), "owner.json")
		require.NoError(t, os.WriteFile(staged, archive, 0600))
		ctx := importer.WithUploadSource(importer.WithUntrustedImport(db.WithProfile(t.Context(), 1)), staged)
		require.NoError(t, imports.ImportKoitoFile(ctx, store, "1/owner-tunetrail.json"))
		got, _ := history(t, store)
		require.Equal(t, want, got)
		// An owner never reaches the tracks and the album that nobody has listened to.
		require.Equal(t, allTracks+sharedTracks-sharedListens, count(t, dir, "tracks"))
		require.Equal(t, allReleases+1, count(t, dir, "releases"))
		require.Equal(t, allArtists, count(t, dir, "artists"))
	})
	t.Run("empty database", func(t *testing.T) {
		store := open(0, 0, 0)
		result := upload(store)
		require.Equal(t, importer.Result{Processed: allListens, Imported: allListens}, result)
		got, restored := history(t, store)
		require.Equal(t, want, got)
		require.Equal(t, allTracks, count(t, dir, "tracks"))
		// The restore keeps every exported field and event ID.
		var before, after export.KoitoExport
		require.NoError(t, json.Unmarshal(archive, &before))
		require.NoError(t, json.Unmarshal(restored, &after))
		identity := func(doc export.KoitoExport) map[string]string {
			result := map[string]string{}
			for _, l := range doc.Listens {
				result[l.Identity.EventNamespace+"/"+l.Identity.EventID] = fmt.Sprintf("%s|%s|%s|%s|%d", l.ListenedAt, l.Client,
					l.Identity.Origin, l.Identity.Provenance, l.Track.Duration)
			}
			return result
		}
		require.Equal(t, identity(before), identity(after))
		require.Equal(t, importer.Result{Processed: allListens, Duplicates: allListens}, upload(store))
	})
}
