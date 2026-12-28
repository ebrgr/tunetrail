package catalog

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/images"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestStartupBackfillStopsOnCancel visits no further item once the shutdown cancels the walk (#86).
func TestStartupBackfillStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	visited := 0
	attempted, cut, err := startupBackfill(ctx, 1,
		func(int32) ([]int32, error) { return []int32{1, 2, 3}, nil },
		func(id int32) int32 { return id },
		func(int32) { visited++; cancel() },
	)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, cut)
	require.Equal(t, 1, attempted)
	require.Equal(t, 1, visited)
}

// TestImageLookupInterruption reports a provider that ran out of time, but not a shutdown (#86).
func TestImageLookupInterruption(t *testing.T) {
	original := lookupAlbumImage
	t.Cleanup(func() { lookupAlbumImage = original })
	lookupAlbumImage = func(ctx context.Context, _ images.AlbumImageOpts) (string, error) { return "", ctx.Err() }
	var out bytes.Buffer
	ctx := logger.NewContext(logger.New(&out, zerolog.ErrorLevel))

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.False(t, fetchAlbumImage(cancelled, nil, &models.Album{Title: "Album"}, nil))
	require.Empty(t, out.String())

	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	require.False(t, fetchAlbumImage(expired, nil, &models.Album{Title: "Album"}, nil))
	require.Contains(t, out.String(), "Failed to fetch album image")
}
