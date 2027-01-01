package engine

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/testfixtures"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

func TestPreparedUploadsCountAndScope(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	dir := t.TempDir()
	mb := &mbz.MbzErrorCaller{}
	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	member, err := zw.Create("listens/data.jsonl")
	require.NoError(t, err)
	_, err = member.Write([]byte(`{"listened_at":1700000000,"track_metadata":{"artist_name":"Fictional Artist LB","track_name":"Fictional Track LB","release_name":"Fictional Album LB"}}` + "\n"))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	cases := map[string][]byte{
		"spotify":      []byte(`[{"ts":"2023-11-14T22:13:20Z","master_metadata_track_name":"Fictional Track S","master_metadata_album_artist_name":"Fictional Artist S","master_metadata_album_album_name":"Fictional Album S","reason_end":"trackdone","ms_played":100000},{"reason_end":"skip"}]`),
		"maloja":       []byte(`{"scrobbles":[{"time":1700000000,"track":{"artists":["Fictional Artist M"],"title":"Fictional Track M","album":{"albumtitle":"Fictional Album M"}}}]}`),
		"lastfm":       []byte(`[{"track":[{"artist":{"#text":"Fictional Artist F"},"album":{"#text":"Fictional Album F"},"name":"Fictional Track F","date":{"uts":"1700000000"}}]}]`),
		"koito":        []byte(`{"version":"1","user":"unrelated","listens":[{"listened_at":"2023-11-14T22:13:20Z","track":{"aliases":[{"alias":"Fictional Track K","is_primary":true}]},"album":{"aliases":[{"alias":"Fictional Album K","is_primary":true}]},"artists":[{"aliases":[{"alias":"Fictional Artist K","is_primary":true}]}]}]}`),
		"listenbrainz": z.Bytes(),
		// ISSUE-111: TuneTrail exports keep the Koito JSON schema under the new name.
		"tunetrail": []byte(`{"version":"1","user":"unrelated","listens":[{"listened_at":"2023-11-14T22:13:20Z","track":{"aliases":[{"alias":"Fictional Track T","is_primary":true}]},"album":{"aliases":[{"alias":"Fictional Album T","is_primary":true}]},"artists":[{"aliases":[{"alias":"Fictional Artist T","is_primary":true}]}]}]}`),
	}
	for format, content := range cases {
		t.Run(format, func(t *testing.T) {
			f := filepath.Join(dir, format)
			require.NoError(t, os.WriteFile(f, content, 0600))
			result, err := TestImports().Upload(ctx, a.store, mb, 2, format, f)
			require.NoError(t, err)
			require.Equal(t, 1, result.Pending)
			resolveFixtureHistory(t, a)
			require.Zero(t, result.Duplicates)
			if format == "spotify" {
				require.Equal(t, 1, result.Ignored)
			}
			result, err = TestImports().Upload(ctx, a.store, mb, 2, format, f)
			require.NoError(t, err)
			require.Zero(t, result.Imported)
			require.Equal(t, 1, result.Duplicates)
			require.Zero(t, result.Errors)
		})
	}
	// More than one export page, including negative timestamps and same-time distinct tracks.
	require.NoError(t, a.store.Exec(`INSERT INTO listens(track_id,listened_at,profile_id,client,event_id,origin) SELECT id,-100,2,'test',lower(hex(randomblob(16))),'native_import' FROM tracks LIMIT 2`))
	require.NoError(t, a.store.Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<1005) INSERT INTO listens(track_id,listened_at,profile_id,client,event_id,origin) SELECT (SELECT min(id) FROM tracks),x,2,'test',lower(hex(randomblob(16))),'native_import' FROM n`))
	profile, err := a.store.GetListeningProfileByID(ctx, 2)
	require.NoError(t, err)
	var output bytes.Buffer
	require.NoError(t, export.ExportData(ctx, profile, a.store, &output))
	var doc export.KoitoExport
	require.NoError(t, json.Unmarshal(output.Bytes(), &doc))
	require.Len(t, doc.Listens, 1013) // six formats (tunetrail added in ISSUE-111) plus 1007 inserted
	negative := 0
	for _, l := range doc.Listens {
		if l.ListenedAt.Unix() == -100 {
			negative++
		}
	}
	require.Equal(t, 2, negative)
	count, err := a.store.ProfileListenCount(ctx, 2)
	require.NoError(t, err)
	require.EqualValues(t, 1013, count)
	count, err = a.store.ProfileListenCount(ctx, 3)
	require.NoError(t, err)
	require.Zero(t, count)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	f := filepath.Join(dir, "cancelled")
	require.NoError(t, os.WriteFile(f, []byte(`[]`), 0600))
	result, err := TestImports().Upload(cancelled, a.store, mb, 2, "spotify", f)
	require.Error(t, err)
	require.Equal(t, 1, result.Errors)
	// Malformed JSON never becomes a pending file in the boot import directory.
	f = filepath.Join(dir, "bad")
	require.NoError(t, os.WriteFile(f, []byte(`[] {}`), 0600))
	result, err = TestImports().Upload(ctx, a.store, mb, 2, "spotify", f)
	require.Error(t, err)
	require.Equal(t, 1, result.Errors)
}

func TestUploadLimitsRejectAndDoNotQueue(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	dir := t.TempDir()
	mb := &mbz.MbzErrorCaller{}
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, b, 0600))
		return p
	}
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	entry, err := zw.Create("listens/long.jsonl")
	require.NoError(t, err)
	_, err = entry.Write(bytes.Repeat([]byte("x"), (1<<20)+1))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	result, err := TestImports().Upload(ctx, a.store, mb, 2, "listenbrainz", write("long.zip", archive.Bytes()))
	require.Error(t, err)
	require.Equal(t, 1, result.Errors)
	var empty bytes.Buffer
	zw = zip.NewWriter(&empty)
	require.NoError(t, zw.Close())
	result, err = TestImports().Upload(ctx, a.store, mb, 2, "listenbrainz", write("empty.zip", empty.Bytes()))
	require.Error(t, err)
	require.Equal(t, 1, result.Errors)
	dense := append([]byte("["), bytes.Repeat([]byte("{},"), 250001)...)
	dense = append(dense, []byte("{}]")...)
	result, err = TestImports().Upload(ctx, a.store, mb, 2, "spotify", write("dense.json", dense))
	require.ErrorIs(t, err, importer.ErrInvalidFile)
	require.Zero(t, result.Imported)
	count, err := a.store.ProfileListenCount(ctx, 2)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestUploadArchiveFailureReportsPartial(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	testfixtures.Profile(t, a.store, 99, "archive-fail", "Archive failure", 123)
	dir := filepath.Join(cfg.ConfigDir(), "import_complete")
	require.NoError(t, os.MkdirAll(dir, 0700))
	block := filepath.Join(dir, "99")
	require.NoError(t, os.WriteFile(block, []byte("block"), 0600))
	t.Cleanup(func() { _ = os.Remove(block) })
	input := filepath.Join(t.TempDir(), "fixture.json")
	require.NoError(t, os.WriteFile(input, []byte(`[{"ts":"2023-11-14T22:13:20Z","master_metadata_track_name":"Archive Track","master_metadata_album_artist_name":"Archive Artist","reason_end":"trackdone"}]`), 0600))
	result, err := TestImports().Upload(ctx, a.store, &mbz.MbzErrorCaller{}, 99, "spotify", input)
	require.Error(t, err)
	require.Equal(t, 1, result.Pending)
	resolveFixtureHistory(t, a)
	require.Equal(t, 1, result.Errors)
	count, err := a.store.ProfileListenCount(ctx, 99)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}

// Koito PR #373: ListenBrainz exports may carry a decimal listened_at; keep the whole seconds.
func TestListenBrainzImportAcceptsDecimalTimestamp(t *testing.T) {
	a := newProfileTestApp(t)
	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	member, err := zw.Create("listens/data.jsonl")
	require.NoError(t, err)
	_, err = member.Write([]byte(`{"listened_at":1700000100.75,"track_metadata":{"artist_name":"Fictional Artist D","track_name":"Fictional Track D","release_name":"Fictional Album D"}}` + "\n"))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	f := filepath.Join(t.TempDir(), "listenbrainz")
	require.NoError(t, os.WriteFile(f, z.Bytes(), 0600))
	result, err := TestImports().Upload(context.Background(), a.store, &mbz.MbzErrorCaller{}, 2, "listenbrainz", f)
	require.NoError(t, err)
	require.Equal(t, 1, result.Pending)
	resolveFixtureHistory(t, a)
	require.Zero(t, result.Errors)
	var n int
	require.NoError(t, a.store.QueryRow(`SELECT COUNT(*) FROM listens WHERE profile_id=2 AND listened_at=1700000100`).Scan(&n))
	require.Equal(t, 1, n)
}
