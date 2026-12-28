package engine

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// A length below zero in an imported file is unknown, so the listen is kept and the export of the
// profile can be imported again (#91).
func TestImportedNegativeLengthIsUnknown(t *testing.T) {
	archive := func(info string) []byte {
		var z bytes.Buffer
		zw := zip.NewWriter(&z)
		member, err := zw.Create("listens/data.jsonl")
		require.NoError(t, err)
		_, err = member.Write([]byte(`{"listened_at":1700000000,"track_metadata":{"artist_name":"Artist","track_name":"Below zero","release_name":"Album","additional_info":{` + info + `}}}` + "\n"))
		require.NoError(t, err)
		require.NoError(t, zw.Close())
		return z.Bytes()
	}
	for _, tc := range []struct {
		name, format string
		content      []byte
	}{
		{"seconds", "listenbrainz", archive(`"duration":-245`)},
		{"milliseconds", "listenbrainz", archive(`"duration_ms":-245000`)},
		{"spotify", "spotify", []byte(`[{"ts":"2023-11-14T22:13:20Z","master_metadata_track_name":"Below zero","master_metadata_album_artist_name":"Artist","master_metadata_album_album_name":"Album","reason_end":"trackdone","ms_played":-245000}]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newProfileTestApp(t)
			mb := &mbz.MbzErrorCaller{}
			file := filepath.Join(t.TempDir(), "history")
			require.NoError(t, os.WriteFile(file, tc.content, 0600))
			_, err := importer.Upload(t.Context(), a.store, mb, 2, tc.format, file)
			require.NoError(t, err)
			resolveFixtureHistory(t, a)
			var length int64
			require.NoError(t, a.store.QueryRow(`SELECT duration FROM tracks_with_title WHERE title='Below zero'`).Scan(&length))
			require.Zero(t, length)

			profile, err := a.store.GetListeningProfileByID(t.Context(), 2)
			require.NoError(t, err)
			var output bytes.Buffer
			require.NoError(t, export.ExportData(t.Context(), profile, a.store, &output))
			copied := filepath.Join(t.TempDir(), "export")
			require.NoError(t, os.WriteFile(copied, output.Bytes(), 0600))
			_, err = importer.Upload(t.Context(), a.store, mb, 2, "tunetrail", copied)
			require.NoError(t, err)
		})
	}
}
