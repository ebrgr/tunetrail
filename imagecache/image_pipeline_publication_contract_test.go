package imagecache

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	webp "github.com/SeriousBug/webp-go-pure/std"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// cache033 returns a new isolated cache without touching the user's files.
func cache033(t *testing.T) *Cache {
	t.Helper()
	return New(t.TempDir())
}

// png033 returns an asymmetric image used for actual cache publication.
func png033(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 256, 144))))
	return b.Bytes()
}

// TestPipelineCacheCompatibility reads a legacy source and shares one derivative among callers.
func TestPipelineCacheCompatibility(t *testing.T) {
	c := cache033(t)
	id := uuid.New()
	source := c.BuildImagePath(id, ImageSizeSource)
	old, err := os.ReadFile("../test_assets/images033/legacy-small.webp")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0755))
	require.NoError(t, os.WriteFile(source, old, 0600))
	const count = 20
	errs := make(chan error, count)
	var start sync.WaitGroup
	start.Add(1)
	for range count {
		go func() {
			start.Wait()
			info, err := c.GetImage(id, "128x128.webp")
			if err == nil && info.Mime != "image/webp" {
				err = errors.New("unexpected MIME")
			}
			errs <- err
		}()
	}
	start.Done()
	for range count {
		require.NoError(t, <-errs)
	}
	saved, err := os.ReadFile(source)
	require.NoError(t, err)
	require.Equal(t, old, saved)
	result, err := os.ReadFile(c.BuildImagePath(id, ImageSizeSmall))
	require.NoError(t, err)
	decoded, err := webp.DecodeBytes(result)
	require.NoError(t, err)
	require.Equal(t, image.Pt(48, 48), decoded.Bounds().Size())
}

// TestPipelineFailures never replaces an existing source after a failed transform.
func TestPipelineFailures(t *testing.T) {
	c := cache033(t)
	id := uuid.New()
	require.NoError(t, c.SaveImage(id, bytes.NewReader(png033(t))))
	source := c.BuildImagePath(id, ImageSizeSource)
	before, err := os.ReadFile(source)
	require.NoError(t, err)
	require.Error(t, c.SaveImage(id, bytes.NewReader([]byte("broken"))))
	require.ErrorIs(t, c.SaveImage(id, io.LimitReader(zero033{}, imagepipeline.MaxBytes+1)), imagepipeline.ErrTooLarge)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, c.SaveImageContext(ctx, id, bytes.NewReader(png033(t))), context.Canceled)
	after, err := os.ReadFile(source)
	require.NoError(t, err)
	require.Equal(t, before, after)
	entries, err := os.ReadDir(filepath.Dir(source))
	require.NoError(t, err)
	for _, entry := range entries {
		require.NotContains(t, entry.Name(), ".image-")
	}
	_, err = c.GetImage(uuid.New(), "64x64.webp")
	require.ErrorIs(t, err, os.ErrNotExist)
}

type zero033 struct{}

// Read supplies an unlimited input without allocating the whole stream.
func (zero033) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// TestIndependentImages exercises separate IDs without sharing cache data.
func TestIndependentImages(t *testing.T) {
	c := cache033(t)
	data := png033(t)
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	errs := make(chan error, len(ids))
	for _, id := range ids {
		go func(id uuid.UUID) { errs <- c.SaveImage(id, bytes.NewReader(data)) }(id)
	}
	for range ids {
		require.NoError(t, <-errs)
	}
	for _, id := range ids {
		_, err := os.Stat(c.BuildImagePath(id, ImageSizeSource))
		require.NoError(t, err)
	}
}

// TestCanceledPublication leaves the prior file intact when cancellation precedes rename.
func TestCanceledPublication(t *testing.T) {
	c := cache033(t)
	id := uuid.New()
	require.NoError(t, c.saveImage(id, ImageSizeSource, bytes.NewReader([]byte("previous"))))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	input := &pausedReader{started: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- c.saveImageContext(ctx, id, ImageSizeSource, input) }()
	<-input.started
	cancel()
	close(input.resume)
	require.ErrorIs(t, <-done, context.Canceled)
	got, err := os.ReadFile(c.BuildImagePath(id, ImageSizeSource))
	require.NoError(t, err)
	require.Equal(t, []byte("previous"), got)
}

type brokenWrite033 struct{}

// Read fails after supplying bytes to simulate a failed temporary-file write path.
func (brokenWrite033) Read(p []byte) (int, error) {
	return copy(p, "partial"), errors.New("injected read failure")
}

// TestPublicationFailure never publishes a partial temporary file.
func TestPublicationFailure(t *testing.T) {
	c := cache033(t)
	id := uuid.New()
	require.NoError(t, c.saveImage(id, ImageSizeSource, bytes.NewReader([]byte("previous"))))
	require.Error(t, c.saveImage(id, ImageSizeSource, brokenWrite033{}))
	source := c.BuildImagePath(id, ImageSizeSource)
	got, err := os.ReadFile(source)
	require.NoError(t, err)
	require.Equal(t, []byte("previous"), got)
	entries, err := os.ReadDir(filepath.Dir(source))
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

// TestPublicationWaitCancellation does not need the current holder to release the gate.
func TestPublicationWaitCancellation(t *testing.T) {
	c := cache033(t)
	unlock := c.LockPublication()
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := c.LockPublicationContext(ctx); result <- err }()
	cancel()
	select {
	case err := <-result:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("publication wait did not cancel")
	}
}

// TestPublicationReservations checks reference counting, idempotence and canceled admission.
func TestPublicationReservations(t *testing.T) {
	c := cache033(t)
	id := uuid.New()
	first, err := c.ReservePublication(context.Background(), id)
	require.NoError(t, err)
	second, err := c.ReservePublication(context.Background(), id)
	require.NoError(t, err)
	first()
	first()
	unlock := c.LockPublication()
	require.True(t, c.PublicationReservedLocked(id))
	unlock()
	second()
	unlock = c.LockPublication()
	require.False(t, c.PublicationReservedLocked(id))
	unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.ReservePublication(ctx, id)
	require.ErrorIs(t, err, context.Canceled)
	_, err = c.ReservePublication(context.Background(), uuid.Nil)
	require.Error(t, err)
}
