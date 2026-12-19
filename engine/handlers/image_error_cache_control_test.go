package handlers

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// cacheStore258 lets any image through the gate and fails source lookups with a chosen error.
type cacheStore258 struct {
	imageAccessStore
	db.ListeningImageStore
	sourceErr error
}

// ListeningImageExists authorizes the fictional image.
func (cacheStore258) ListeningImageExists(context.Context, uuid.UUID, int32, int32) (bool, error) {
	return true, nil
}

// GetImageSource reports why a missing cache entry cannot be recovered.
func (s cacheStore258) GetImageSource(context.Context, uuid.UUID) (string, error) {
	return "", s.sourceErr
}

// blockedReader258 keeps a processing slot occupied until released.
type blockedReader258 struct{ release <-chan struct{} }

// Read blocks and then ends the input.
func (r blockedReader258) Read([]byte) (int, error) {
	<-r.release
	return 0, io.EOF
}

// TestImageErrorsAreNotCached keeps the long public cache away from error responses.
func TestImageErrorsAreNotCached(t *testing.T) {
	const public, private = "public, max-age=2592000", "private, no-store"
	dir := t.TempDir()
	require.NoError(t, cfg.Load(func(k string) string {
		if k == cfg.CONFIG_DIR_ENV {
			return dir
		}
		return ""
	}, "test"))
	get := func(store cacheStore258, id uuid.UUID, headers ...string) *httptest.ResponseRecorder {
		router := chi.NewRouter()
		router.With(ImageAccess(store)).Get("/image/{image_id}/{filename}", ImageHandler(store))
		r := httptest.NewRequest("GET", "/image/"+id.String()+"/128x128.webp", nil)
		if len(headers) == 1 {
			r.Header.Set("If-None-Match", headers[0])
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		require.Equal(t, "Cookie", w.Header().Get("Vary"))
		return w
	}
	check := func(w *httptest.ResponseRecorder, code int, cache string) {
		require.Equal(t, code, w.Code, w.Body.String())
		require.Equal(t, cache, w.Header().Get("Cache-Control"))
	}

	check(get(cacheStore258{sourceErr: db.ErrNotFound}, uuid.New()), http.StatusNotFound, private)
	check(get(cacheStore258{sourceErr: errors.New("fictional failure")}, uuid.New()), http.StatusInternalServerError, private)

	// A cached source whose variant is still missing needs a processing slot.
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 300, 300))))
	id := uuid.New()
	t.Cleanup(func() { _ = imagecache.DeleteImage(id) })
	source := imagecache.BuildImagePath(id, imagecache.ImageSizeSource)
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0o755))
	require.NoError(t, os.WriteFile(source, data.Bytes(), 0o644))

	release, done := make(chan struct{}), make(chan struct{})
	const slots = 5
	for range slots {
		go func() {
			// Retry when the probe below holds the slot for a moment.
			for errors.Is(imagepipeline.WithDecoded(context.Background(), blockedReader258{release}, func(image.Image) error { return nil }), imagepipeline.ErrBusy) {
				time.Sleep(time.Millisecond)
			}
			done <- struct{}{}
		}()
	}
	require.Eventually(t, func() bool {
		// An expiring context keeps this probe from waiting behind the blocked readers.
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		return errors.Is(imagepipeline.WithDecoded(ctx, bytes.NewReader(nil), func(image.Image) error { return nil }), imagepipeline.ErrBusy)
	}, 5*time.Second, 5*time.Millisecond)
	busy := get(cacheStore258{}, id)
	close(release)
	for range slots {
		<-done
	}
	check(busy, http.StatusServiceUnavailable, private)

	served := get(cacheStore258{}, id)
	check(served, http.StatusOK, public)
	check(get(cacheStore258{}, id, served.Header().Get("ETag")), http.StatusNotModified, public)
}
