package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// startupTaskErrors runs one startup task and returns the error lines it left in the log.
func startupTaskErrors(t *testing.T, cancelled bool, name string, task func(context.Context) error) []string {
	t.Helper()
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(logger.NewContext(logger.New(&out, zerolog.TraceLevel)))
	defer cancel()
	if cancelled {
		cancel()
	}
	runStartupTask(ctx, name, task)
	var lines []string
	for line := range strings.Lines(out.String()) {
		if strings.Contains(line, `"level":"error"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestStartupTaskFailure logs a failed task once with its name, and stays silent for a completed
// task or one interrupted by the shutdown (#86).
func TestStartupTaskFailure(t *testing.T) {
	fail := func(context.Context) error { return errors.New("injected") }
	lines := startupTaskErrors(t, false, "track durations", fail)
	require.Len(t, lines, 1)
	require.Contains(t, lines[0], `"task":"track durations"`)
	require.Contains(t, lines[0], "injected")
	require.Empty(t, startupTaskErrors(t, false, "track durations", func(context.Context) error { return nil }))
	require.Empty(t, startupTaskErrors(t, true, "track durations", fail))
}

// TestStartupPruneFailureLogsOnce keeps the image ID in the only line of a failed collection (#86).
func TestStartupPruneFailureLogsOnce(t *testing.T) {
	a := newProfileTestApp(t)
	id := uuid.New()
	file := TestImageCache().BuildImagePath(id, imagecache.ImageSizeSource)
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0755))
	require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
	t.Cleanup(func() { _ = TestImageCache().DeleteImage(id) })
	lines := startupTaskErrors(t, false, "orphaned images", func(ctx context.Context) error {
		return catalog.PruneOrphanedImages(ctx, failingImageStore{a.store}, TestImageCache())
	})
	require.Len(t, lines, 1)
	require.Contains(t, lines[0], "check association of image")
	require.FileExists(t, file)
}
