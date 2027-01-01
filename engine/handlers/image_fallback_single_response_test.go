package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/imagework"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

type missingImageSource struct{ db.ImageStore }

// GetImageSource supplies an invalid fictional URL without making a network call.
func (missingImageSource) GetImageSource(context.Context, uuid.UUID) (string, error) {
	return "://invalid", nil
}

type countedHeader struct {
	*httptest.ResponseRecorder
	calls int
}

// WriteHeader records duplicate attempts to write the same response.
func (w *countedHeader) WriteHeader(status int) { w.calls++; w.ResponseRecorder.WriteHeader(status) }

// TestImageFallbackWritesOneResponse ensures a download error does not continue as success.
func TestImageFallbackWritesOneResponse(t *testing.T) {
	cache := imagecache.New(t.TempDir())
	logger := zerolog.New(io.Discard)
	w := &countedHeader{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	image, err := imageHandlerRedownload(w, req, &logger, missingImageSource{}, cache, imagework.New(5, 30*time.Second), uuid.New(), "64x64.webp")
	require.Error(t, err)
	require.Nil(t, image)
	require.Equal(t, 1, w.calls)
	require.Equal(t, 200, w.Code)
	require.Equal(t, "image/svg+xml", w.Header().Get("Content-Type"))
}
