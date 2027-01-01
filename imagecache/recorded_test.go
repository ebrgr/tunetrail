package imagecache

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestDeadAddressNeedsAServerAnswer marks an address only on 404 and 410. Every failure that can
// be temporary leaves the image as a missing file, and a recovered address clears the marker (#18).
func TestDeadAddressNeedsAServerAnswer(t *testing.T) {
	c := cache033(t)
	ctx := context.Background()
	picture := png033(t)
	var status atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
		if status.Load() == http.StatusOK {
			_, _ = w.Write(picture)
		}
	}))
	defer server.Close()

	for _, code := range []int32{401, 403, 429, 500, 502, 503} {
		id := uuid.New()
		status.Store(code)
		require.Error(t, c.DownloadRecordedImage(ctx, id, server.URL))
		require.Equal(t, FileMissing, c.RecordedFileState(id), code)
	}
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()
	for _, source := range []string{refused.URL, "User Upload", ""} {
		id := uuid.New()
		require.Error(t, c.DownloadRecordedImage(ctx, id, source))
		require.Equal(t, FileMissing, c.RecordedFileState(id), source)
	}

	for _, code := range []int32{404, 410} {
		id := uuid.New()
		status.Store(code)
		require.Error(t, c.DownloadRecordedImage(ctx, id, server.URL))
		require.Equal(t, AddressGone, c.RecordedFileState(id), code)
		// A later temporary failure does not erase what the server answered.
		status.Store(503)
		require.Error(t, c.DownloadRecordedImage(ctx, id, server.URL))
		require.Equal(t, AddressGone, c.RecordedFileState(id))
		status.Store(200)
		require.NoError(t, c.DownloadRecordedImage(ctx, id, server.URL))
		require.Equal(t, FilePresent, c.RecordedFileState(id))
		require.NoFileExists(t, c.gonePath(id))
	}
}
