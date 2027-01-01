package importer_test

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// imageFlagFile returns an import file of the format with at least one admitted listen.
func imageFlagFile(t *testing.T, format string) string {
	t.Helper()
	if format != "listenbrainz" {
		return fixture(format)
	}
	path := filepath.Join(t.TempDir(), "listenbrainz.zip")
	f, err := os.Create(path)
	require.NoError(t, err)
	z := zip.NewWriter(f)
	member, err := z.Create("listens/2024/1.jsonl")
	require.NoError(t, err)
	_, err = member.Write([]byte(`{"listened_at":1700000000,"track_metadata":{"artist_name":"Fictional artist","track_name":"First"}}
{"listened_at":1700000300,"track_metadata":{"artist_name":"Fictional artist","track_name":"Second"}}
`))
	require.NoError(t, err)
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())
	return path
}

// resolveAll processes every open receipt.
func resolveAll(t *testing.T, store *recordingStore) {
	t.Helper()
	for {
		found, err := store.ResolveNextIngest(t.Context(), &mbz.MbzErrorCaller{})
		require.NoError(t, err)
		if !found {
			return
		}
	}
}

// storedCount runs one count query on the test database.
func storedCount(t *testing.T, store *recordingStore, query string) int {
	t.Helper()
	count, err := store.Count(query)
	require.NoError(t, err)
	return count
}

// TestReimportAfterImageSettingRemoval imports again a file whose receipts 0.3.0 saved with the removed
// image setting off (flag stored, the default) or on (flag absent), before and after they are processed
// (#155). The flag only changes the digest, so a receipt without it gains one evidence row and nothing else.
func TestReimportAfterImageSettingRemoval(t *testing.T) {
	for _, format := range append([]string{"listenbrainz"}, streamFormats...) {
		for _, tc := range []struct {
			name                   string
			flag, processed        bool
			observationsPerReceipt int
		}{
			{"setting off, processed", true, true, 0},
			{"setting off, waiting", true, false, 0},
			{"setting on, processed", false, true, 1},
			{"setting on, waiting", false, false, 1},
		} {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				path := imageFlagFile(t, format)
				// Capture the batches of this file, then store them as 0.3.0 did.
				capture := freshStore(t)
				_, err := upload(t, capture, format, path)
				require.NoError(t, err)
				batches := capture.batches
				capture.Close(t.Context())

				store := freshStore(t)
				require.NoError(t, store.SetIngestReview(t.Context(), 1, false))
				admitted := 0
				for _, batch := range batches {
					for i := range batch.Items {
						require.True(t, batch.Items[i].Snapshot.SkipCacheImage, "importers keep writing the flag")
						batch.Items[i].Snapshot.SkipCacheImage = tc.flag
					}
					_, err := store.Sqlite.AdmitOccurrence(t.Context(), batch)
					require.NoError(t, err)
					admitted += len(batch.Items)
				}
				require.Positive(t, admitted)
				stored := 0
				if tc.flag {
					stored = admitted
				}
				require.Equal(t, stored, storedCount(t, store, `SELECT count(*) FROM ingest_events WHERE json_extract(original_snapshot,'$.skip_cache_image')`))
				if tc.processed {
					resolveAll(t, store)
				}
				const outcomes = `SELECT count(*) FROM ingest_events WHERE state IN ('accepted','duplicate')`
				processed := storedCount(t, store, outcomes)
				listens := storedCount(t, store, `SELECT count(*) FROM listens`)

				var result importer.Result
				for range 2 { // A second import adds no more evidence.
					store.results = nil
					result, err = upload(t, store, format, path)
					require.NoError(t, err)
					require.Len(t, store.results, admitted)
					for _, receipt := range store.results {
						require.True(t, receipt.Replay)
						require.Equal(t, !tc.processed, receipt.Pending)
					}
				}
				require.Zero(t, result.Imported)
				require.Zero(t, result.IgnoredAliasConflicts)
				require.Zero(t, result.IgnoredMBIDConflicts)
				require.Equal(t, admitted, storedCount(t, store, `SELECT count(*) FROM ingest_events`))
				require.Equal(t, processed, storedCount(t, store, outcomes))
				require.Equal(t, listens, storedCount(t, store, `SELECT count(*) FROM listens`))
				require.Zero(t, storedCount(t, store, `SELECT count(*) FROM ingest_events WHERE stored_reason_codes LIKE '%conflict%'`))
				require.Equal(t, admitted*tc.observationsPerReceipt, storedCount(t, store, `SELECT count(*) FROM ingest_observations`))

				// Receipts still waiting are processed after the import, with the same outcome.
				resolveAll(t, store)
				require.Equal(t, admitted, storedCount(t, store, outcomes))
				require.Positive(t, storedCount(t, store, `SELECT count(*) FROM listens`))
			})
		}
	}
}
