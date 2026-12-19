package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/internal/testfixtures"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/stretchr/testify/require"
)

// TestUploadClassifiesArchiveFailure distinguishes bad input from an I/O failure after import.
func TestUploadClassifiesArchiveFailure(t *testing.T) {
	a := newProfileTestApp(t)
	testfixtures.Profile(t, a.store, 99, "archive-fail", "Archive failure", 123)
	dir := filepath.Join(cfg.ConfigDir(), "import_complete")
	require.NoError(t, os.MkdirAll(dir, 0700))
	block := filepath.Join(dir, "99")
	require.NoError(t, os.WriteFile(block, []byte("block"), 0600))
	t.Cleanup(func() { _ = os.Remove(block) })
	for _, tc := range []struct {
		name, contents string
		status         int
	}{
		{"invalid", `[ invalid`, 400},
		{"archive failure", `[{"ts":"2023-11-14T22:13:20Z","master_metadata_track_name":"Archive Track","master_metadata_album_artist_name":"Archive Artist","reason_end":"trackdone"}]`, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := a.adminUpload(t, "POST", "/admin/profile/99/import", map[string]string{"format": "spotify"}, "file", "fictional.json", []byte(tc.contents), true)
			require.Equal(t, tc.status, w.Code)
			require.NotContains(t, w.Body.String(), block)
		})
	}
}
