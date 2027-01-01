package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// TestTwoImportSettingsInOneProcess158 gives two importers different folders, pauses and date
// windows in the same process, which the former global configuration did not allow. Each one
// must follow its own values.
func TestTwoImportSettingsInOneProcess158(t *testing.T) {
	ctx := t.Context()
	first, second := t.TempDir(), t.TempDir()
	june := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	july := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	open := &Importer{ConfigDir: first}
	bounded := &Importer{ConfigDir: second, Pause: time.Minute, After: june, Before: july}

	// Folder: a file is read from the import folder of its importer and archived beside it.
	require.Equal(t, filepath.Join(first, "import", "1", "history.json"), open.importPath(ctx, "1/history.json"))
	require.Equal(t, filepath.Join(second, "import", "1", "history.json"), bounded.importPath(ctx, "1/history.json"))
	require.Equal(t, "/staged/upload", bounded.importPath(WithUploadSource(ctx, "/staged/upload"), "1/history.json"))
	source := bounded.importPath(ctx, "1/history.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0700))
	require.NoError(t, os.WriteFile(source, []byte("{}"), 0600))
	require.NoError(t, bounded.finishImport(ctx, "1/history.json", 0))
	require.NoFileExists(t, source)
	require.FileExists(t, filepath.Join(second, "import_complete", "1", "history.json"))
	left, err := os.ReadDir(first)
	require.NoError(t, err)
	require.Empty(t, left, "the other configuration folder was touched")

	// Date window: both ends belong to it, and a zero time leaves that side open.
	for _, moment := range []time.Time{june.Add(-time.Second), june, july, july.Add(time.Second)} {
		require.True(t, open.inImportTimeWindow(moment), moment)
	}
	require.False(t, bounded.inImportTimeWindow(june.Add(-time.Second)))
	require.True(t, bounded.inImportTimeWindow(june))
	require.True(t, bounded.inImportTimeWindow(july))
	require.False(t, bounded.inImportTimeWindow(july.Add(time.Second)))
	onlyAfter, onlyBefore := &Importer{After: june}, &Importer{Before: july}
	require.False(t, onlyAfter.inImportTimeWindow(june.Add(-time.Second)))
	require.True(t, onlyAfter.inImportTimeWindow(july.Add(time.Second)))
	require.True(t, onlyBefore.inImportTimeWindow(june.Add(-time.Second)))
	require.False(t, onlyBefore.inImportTimeWindow(july.Add(time.Second)))

	// Pause between items, on a simulated clock: none, one minute, and a cancelled import.
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		require.NoError(t, open.throttle(t.Context()))
		require.Zero(t, time.Since(start))
		require.NoError(t, bounded.throttle(t.Context()))
		require.Equal(t, time.Minute, time.Since(start))
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, bounded.throttle(cancelled), context.Canceled)
		require.ErrorIs(t, open.throttle(cancelled), context.Canceled)
		require.Equal(t, time.Minute, time.Since(start))
	})
}
