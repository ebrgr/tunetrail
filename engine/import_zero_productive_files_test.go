package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// TestImportErrorContract covers the zero-productive file rule: a Spotify file in
// the wrong format fails with reasons, an empty file and a fully duplicated replay
// stay successful (ISSUE-297).
func TestImportErrorContract(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	mb := &mbz.MbzErrorCaller{}
	write := func(name, content string) string {
		f := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(f, []byte(content), 0600))
		return f
	}

	t.Run("spotify wrong format fails with reasons", func(t *testing.T) {
		// The non-extended export has endTime/artistName keys and no reason_end.
		f := write("wrong", `[{"endTime":"2023-11-14 22:13","artistName":"Fictional Artist","trackName":"Fictional Track","msPlayed":1000},{"endTime":"2023-11-14 22:14","artistName":"Fictional Artist","trackName":"Fictional Track 2","msPlayed":1000}]`)
		result, err := TestImports().Upload(ctx, a.store, mb, 2, "spotify", f)
		require.ErrorIs(t, err, importer.ErrNothingAdmitted)
		require.ErrorIs(t, err, importer.ErrInvalidFile)
		require.Equal(t, 2, result.Processed)
		require.Equal(t, 2, result.Ignored)
		require.Equal(t, 2, result.NotTrackDone)
		require.Zero(t, result.Pending+result.Imported+result.Duplicates)
		require.Contains(t, err.Error(), "not_trackdone=2")
	})

	t.Run("empty files are not failures", func(t *testing.T) {
		for format, content := range map[string]string{"spotify": `[]`, "lastfm": `[]`, "maloja": `{"scrobbles":[]}`} {
			result, err := TestImports().Upload(ctx, a.store, mb, 2, format, write(format, content))
			require.NoError(t, err, format)
			require.Zero(t, result.Processed, format)
		}
	})

	t.Run("zero-byte file is an invalid file, not a success", func(t *testing.T) {
		result, err := TestImports().Upload(ctx, a.store, mb, 2, "spotify", write("zero", ""))
		require.ErrorIs(t, err, importer.ErrInvalidFile)
		require.Equal(t, 1, result.InvalidJSON)
	})

	t.Run("fully duplicated replay is a success", func(t *testing.T) {
		f := write("replay", `[{"ts":"2023-11-14T22:13:20Z","master_metadata_track_name":"Fictional Track R","master_metadata_album_artist_name":"Fictional Artist R","master_metadata_album_album_name":"Fictional Album R","reason_end":"trackdone","ms_played":100000}]`)
		first, err := TestImports().Upload(ctx, a.store, mb, 2, "spotify", f)
		require.NoError(t, err)
		require.Equal(t, 1, first.Pending, "%+v", first)
		// A replay of a still-pending receipt is pending; resolve it first, as a worker would.
		resolveFixtureHistory(t, a)
		second, err := TestImports().Upload(ctx, a.store, mb, 2, "spotify", f)
		require.NoError(t, err)
		require.Equal(t, 1, second.Duplicates)
		require.Zero(t, second.Pending)
	})

	t.Run("reasons are counted per importer", func(t *testing.T) {
		result, err := TestImports().Upload(ctx, a.store, mb, 2, "lastfm", write("lfm", `[{"track":[{"artist":{"#text":""},"name":"T","date":{"uts":"1700000000"}},{"artist":{"#text":"A"},"name":"","date":{"uts":"1700000000"}},{"artist":{"#text":"A"},"name":"T","date":{"uts":"x","#text":"nope"}},{"artist":{"#text":"A"},"name":"Fictional Track L","date":{"uts":"1700000000"}}]}]`))
		require.NoError(t, err)
		require.Equal(t, 1, result.MissingArtist)
		require.Equal(t, 1, result.MissingTitle)
		require.Equal(t, 1, result.BadDate)
		require.Equal(t, 3, result.Ignored)
		require.Equal(t, 1, result.Pending)
		require.Equal(t, "missing_artist=1, missing_title=1, bad_date=1", result.ReasonSummary())
	})

	t.Run("admin upload reports the reason when nothing was admitted", func(t *testing.T) {
		w := a.adminUpload(t, "POST", "/admin/profile/1/import", map[string]string{"format": "spotify"}, "file", "wrong.json", []byte(`[{"endTime":"2023-11-14 22:13","artistName":"A","trackName":"T"}]`), true)
		require.Equal(t, 400, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "not_trackdone=1")
		require.NotContains(t, w.Body.String(), "some records may have been saved")
	})
}
