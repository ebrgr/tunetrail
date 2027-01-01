package importer_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/engine"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// streamFixtureStore clears the shared config directory and opens an empty
// store with the destination profile the import tests use (ISSUE-245).
func streamFixtureStore(t *testing.T) *sqlite.Sqlite {
	t.Helper()
	require.NoError(t, os.RemoveAll(cfg.ConfigDir()))
	require.NoError(t, os.MkdirAll(cfg.ConfigDir(), 0700))
	store, err := sqlite.New()
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })
	testfixtures.Profile(t, store, 1, "default", "Default", 100)
	return store
}

func streamCount(t *testing.T, store *sqlite.Sqlite, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, store.QueryRow(query, args...).Scan(&n))
	return n
}

// v064Archive is the shape of a version 2 archive as the v0.64 exporter wrote
// it for a history that contains a listen without an album and an unlinked
// credit (ISSUE-245, conference fixture of 28/11/2026).
const v064Archive = `{
  "version": "2",
  "exported_at": "2026-11-28T12:30:00Z",
  "user": "default",
  "listens": [
    {
      "identity": {"event_id": "event-1", "event_namespace": "default", "catalog_namespace": "default",
        "occurrence_id": 1, "recording_id": 1, "release_id": 1, "origin": "listenbrainz_api", "provenance": [{"source": "fixture"}]},
      "listened_at": "2023-01-01T00:00:00Z",
      "client": "player",
      "track": {"mbid": null, "duration": 180, "aliases": [{"alias": "One", "source": "Canonical", "is_primary": true}]},
      "album": {"image_url": "", "mbid": null, "aliases": [{"alias": "Album One", "source": "Canonical", "is_primary": true}], "various_artists": false,
        "artists": [{"id": 1, "image_url": "", "mbid": null, "is_primary": true, "aliases": [{"alias": "Artist One", "source": "Canonical", "is_primary": true}]}]},
      "artists": [{"id": 1, "image_url": "", "mbid": null, "is_primary": true, "aliases": [{"alias": "Artist One", "source": "Canonical", "is_primary": true}]}]
    },
    {
      "identity": {"event_id": "event-2", "event_namespace": "default", "catalog_namespace": "default",
        "occurrence_id": 2, "recording_id": 2, "release_id": 1, "origin": "listenbrainz_api", "provenance": [{"source": "fixture"}]},
      "listened_at": "2023-01-01T00:10:00Z",
      "client": "player",
      "track": {"mbid": null, "duration": 180, "aliases": [{"alias": "Two", "source": "Canonical", "is_primary": true}]},
      "album": {"image_url": "", "mbid": null, "aliases": [{"alias": "Album One", "source": "Canonical", "is_primary": true}], "various_artists": false,
        "artists": [{"id": 1, "image_url": "", "mbid": null, "is_primary": true, "aliases": [{"alias": "Artist One", "source": "Canonical", "is_primary": true}]}]},
      "artists": [{"id": 1, "image_url": "", "mbid": null, "is_primary": true, "aliases": [{"alias": "Artist One", "source": "Canonical", "is_primary": true}]}]
    },
    {
      "identity": {"event_id": "second-event", "event_namespace": "default", "catalog_namespace": "default",
        "occurrence_id": 1, "recording_id": 1, "release_id": 1, "origin": "listenbrainz_api", "provenance": [{"source": "fixture"}]},
      "listened_at": "2023-01-01T00:01:40Z",
      "client": "second client",
      "track": {"mbid": null, "duration": 180, "aliases": [{"alias": "Edited", "source": "Canonical", "is_primary": true}]},
      "album": {"image_url": "", "mbid": null, "aliases": [{"alias": "Album One", "source": "Canonical", "is_primary": true}], "various_artists": false,
        "artists": [{"id": 1, "image_url": "", "mbid": null, "is_primary": true, "aliases": [{"alias": "Artist One", "source": "Canonical", "is_primary": true}]}]},
      "artists": [{"id": 1, "image_url": "", "mbid": null, "is_primary": true, "aliases": [{"alias": "Artist One", "source": "Canonical", "is_primary": true}]}]
    },
    {
      "identity": {"event_id": "no-release", "event_namespace": "default", "catalog_namespace": "default",
        "occurrence_id": 90, "recording_id": 3, "release_id": null, "origin": "spotify_import", "provenance": [{"source": "fixture"}]},
      "listened_at": "2023-01-01T00:02:00Z",
      "client": "Spotify",
      "track": {"mbid": null, "duration": 0, "aliases": [{"alias": "Unreleased", "source": "Canonical", "is_primary": true}]},
      "album": {"image_url": "", "mbid": null, "aliases": null, "various_artists": false},
      "artists": [{"is_primary": true, "aliases": [{"alias": "Credit", "source": "Canonical", "is_primary": true}]}]
    }
  ]
}`

// TestKoitoStreamImports064Archive restores a v0.64 archive through the upload
// path twice: the listen without an album and the unlinked credit are kept, and
// the second import saves nothing (ISSUE-245).
func TestKoitoStreamImports064Archive(t *testing.T) {
	store := streamFixtureStore(t)
	source := filepath.Join(t.TempDir(), "koito_old.json")
	require.NoError(t, os.WriteFile(source, []byte(v064Archive), 0600))
	ctx := db.WithProfile(t.Context(), 1)

	first, err := imports.Upload(ctx, store, &mbz.MbzErrorCaller{}, 1, "tunetrail", source)
	require.NoError(t, err)
	require.Equal(t, importer.Result{Processed: 4, Imported: 4}, first)
	require.Equal(t, 4, streamCount(t, store, `SELECT count(*) FROM listens WHERE profile_id=1`))
	require.Equal(t, 1, streamCount(t, store, `SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.profile_id=1 AND o.release_id IS NULL`))
	require.Equal(t, 1, streamCount(t, store, `SELECT count(*) FROM occurrence_credits WHERE name='Credit'`))
	require.Equal(t, 1, streamCount(t, store, `SELECT count(*) FROM listens WHERE profile_id=1 AND client='second client'`))
	require.Equal(t, 1, streamCount(t, store, `SELECT count(*) FROM releases`))
	require.Equal(t, 2, streamCount(t, store, `SELECT count(*) FROM artists`))
	require.Equal(t, 3, streamCount(t, store, `SELECT count(*) FROM occurrences`))

	second, err := imports.Upload(ctx, store, &mbz.MbzErrorCaller{}, 1, "tunetrail", source)
	require.NoError(t, err)
	require.Equal(t, importer.Result{Processed: 4, Duplicates: 4}, second)
	require.Equal(t, 4, streamCount(t, store, `SELECT count(*) FROM listens WHERE profile_id=1`))
	require.Equal(t, 1, streamCount(t, store, `SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.profile_id=1 AND o.release_id IS NULL`))
	require.Equal(t, 1, streamCount(t, store, `SELECT count(*) FROM occurrence_credits WHERE name='Credit'`))
	require.Equal(t, 2, streamCount(t, store, `SELECT count(*) FROM artists`))
	require.Equal(t, 1, streamCount(t, store, `SELECT count(*) FROM releases`))
}

// TestKoitoStreamRejectsHostileUploads proves the new streamed limits still
// refuse hostile archives through the real import path (ISSUE-245).
func TestKoitoStreamRejectsHostileUploads(t *testing.T) {
	store := streamFixtureStore(t)
	ctx := db.WithProfile(t.Context(), 1)
	cases := []struct {
		name, doc, want string
	}{
		{"giant listen", `{"version":"2","listens":[{"x":"` + huge(1<<20) + `"}]}`, "item exceeds size limit"},
		{"giant string", `{"version":"2","listens":[{"listened_at":"2023-01-01T00:00:00Z","track":{"duration":1,"aliases":[{"alias":"` + huge(70<<10) + `","is_primary":true}]},"album":{"aliases":[{"alias":"A","is_primary":true}]},"artists":[{"aliases":[{"alias":"B","is_primary":true}]}]}]}`, "string exceeds size limit"},
		{"deep nesting", `{"version":"2","user":` + hugeNest(100) + `}`, "depth limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "hostile.json")
			require.NoError(t, os.WriteFile(source, []byte(tc.doc), 0600))
			_, err := imports.Upload(ctx, store, &mbz.MbzErrorCaller{}, 1, "tunetrail", source)
			require.ErrorIs(t, err, importer.ErrInvalidFile)
			require.ErrorContains(t, err, tc.want)
			require.Zero(t, streamCount(t, store, `SELECT count(*) FROM listens WHERE profile_id=1`))
		})
	}
}

func huge(bytes int) string {
	buf := make([]byte, bytes)
	for i := range buf {
		buf[i] = 'y'
	}
	return string(buf)
}

func hugeNest(depth int) string {
	out := ""
	for range depth {
		out += "["
	}
	for range depth {
		out += "]"
	}
	return out
}

// TestKoitoStreamRestoresLargeHistory imports a fictional 250,000-listen
// TuneTrail archive through the upload path and again through the import
// folder, measuring peak heap and duration for the evidence record (ISSUE-245).
func TestKoitoStreamRestoresLargeHistory(t *testing.T) {
	const listens = 250000
	const tracks, releases, artists = 2500, 250, 50
	store := streamFixtureStore(t)

	archive := filepath.Join(t.TempDir(), "history.json")
	fileSize := writeLargeArchive(t, archive, listens)

	// Upload path, as the import screen uses it.
	uploadPeak, uploadElapsed := measurePeakHeap(t, func() {
		result, err := imports.Upload(t.Context(), store, &mbz.MbzErrorCaller{}, 1, "tunetrail", archive)
		require.NoError(t, err)
		require.Equal(t, listens, result.Imported)
		require.Equal(t, listens, result.Processed)
	})
	require.Equal(t, []int{listens, listens, tracks, releases, artists}, []int{
		streamCount(t, store, `SELECT count(*) FROM listens WHERE profile_id=1`),
		streamCount(t, store, `SELECT count(*) FROM archive_events WHERE profile_id=1`),
		streamCount(t, store, `SELECT count(*) FROM occurrences`),
		streamCount(t, store, `SELECT count(*) FROM releases`),
		streamCount(t, store, `SELECT count(*) FROM artists`),
	})

	// Startup import path over the same history: everything is recognized and
	// nothing is duplicated.
	target := filepath.Join(cfg.ConfigDir(), "import", "1", "history-tunetrail.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0700))
	copyArchive(t, archive, target)
	folderPeak, folderElapsed := measurePeakHeap(t, func() {
		engine.RunImporter(logger.Get(), store, &mbz.MbzErrorCaller{}, imports)
		// A finished file leaves the boot queue.
		require.NoFileExists(t, target)
	})
	require.Equal(t, []int{listens, listens, tracks, releases, artists}, []int{
		streamCount(t, store, `SELECT count(*) FROM listens WHERE profile_id=1`),
		streamCount(t, store, `SELECT count(*) FROM archive_events WHERE profile_id=1`),
		streamCount(t, store, `SELECT count(*) FROM occurrences`),
		streamCount(t, store, `SELECT count(*) FROM releases`),
		streamCount(t, store, `SELECT count(*) FROM artists`),
	})

	t.Logf("MEDIDA upload: %d listens, file %d bytes, %s, peak heap ~%d MiB", listens, fileSize, uploadElapsed, uploadPeak>>20)
	t.Logf("MEDIDA folder: %d listens, %s, peak heap ~%d MiB", listens, folderElapsed, folderPeak>>20)
}

// measurePeakHeap samples the heap while run executes and reports the largest
// observed allocation together with the elapsed time (ISSUE-245).
func measurePeakHeap(t *testing.T, run func()) (peak uint64, elapsed time.Duration) {
	t.Helper()
	started := time.Now()
	stop := make(chan struct{})
	sampled := make(chan uint64, 1)
	go func() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		var m runtime.MemStats
		var max uint64
		sample := func() {
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > max {
				max = m.HeapAlloc
			}
		}
		for {
			select {
			case <-stop:
				sample()
				sampled <- max
				return
			case <-ticker.C:
				sample()
			}
		}
	}()
	run()
	close(stop)
	return <-sampled, time.Since(started)
}

// writeLargeArchive writes a version 2 TuneTrail archive with the given number
// of fictional listens, in the indented shape the exporter produces, and
// returns the file size.
func writeLargeArchive(t *testing.T, path string, listens int) int64 {
	t.Helper()
	f, err := os.Create(path)
	require.NoError(t, err)
	defer f.Close()
	w := bufio.NewWriterSize(f, 1<<20)
	_, err = fmt.Fprintf(w, "{\n  \"version\": \"2\",\n  \"exported_at\": \"2026-01-01T00:00:00Z\",\n  \"user\": \"default\",\n  \"listens\": [\n")
	require.NoError(t, err)
	for i := range listens {
		if i != 0 {
			_, err = w.WriteString(",\n")
			require.NoError(t, err)
		}
		raw, err := json.MarshalIndent(largeListen(i), "    ", "  ")
		require.NoError(t, err)
		_, err = w.WriteString("    ")
		require.NoError(t, err)
		_, err = w.Write(raw)
		require.NoError(t, err)
	}
	_, err = w.WriteString("\n  ]\n}\n")
	require.NoError(t, err)
	require.NoError(t, w.Flush())
	info, err := f.Stat()
	require.NoError(t, err)
	return info.Size()
}

func copyArchive(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	require.NoError(t, err)
	defer src.Close()
	dst, err := os.Create(to)
	require.NoError(t, err)
	defer dst.Close()
	_, err = io.Copy(dst, src)
	require.NoError(t, err)
}

// largeListen builds one fictional archive listen; the small catalog reuses
// tracks, albums and artists across the history, as real archives do.
func largeListen(i int) *export.KoitoListen {
	trackID := i%2500 + 1
	release := int32(i%250 + 1)
	artist := int32(i%50 + 1)
	return &export.KoitoListen{
		Identity: &export.ArchiveIdentity{
			EventID:          fmt.Sprintf("ev-%07d", i+1),
			EventNamespace:   "default",
			CatalogNamespace: "default",
			OccurrenceID:     int32(trackID),
			RecordingID:      int64(trackID),
			ReleaseID:        &release,
			Origin:           "listenbrainz_api",
			Provenance:       json.RawMessage(`[{"source":"fixture"}]`),
		},
		ListenedAt: time.Unix(1700000000+int64(i)*10, 0).UTC(),
		Client:     "player",
		Track: export.KoitoTrack{
			Duration: 200,
			Aliases:  []models.Alias{{Alias: fmt.Sprintf("Track %d", trackID), Source: "Canonical", Primary: true}},
		},
		Album: export.KoitoAlbum{
			Aliases: []models.Alias{{Alias: fmt.Sprintf("Album %d", release), Source: "Canonical", Primary: true}},
			Artists: []export.KoitoArtist{{ID: artist, IsPrimary: true,
				Aliases: []models.Alias{{Alias: fmt.Sprintf("Artist %d", artist), Source: "Canonical", Primary: true}}}},
		},
		Artists: []export.KoitoArtist{{ID: artist, IsPrimary: true,
			Aliases: []models.Alias{{Alias: fmt.Sprintf("Artist %d", artist), Source: "Canonical", Primary: true}}}},
	}
}
