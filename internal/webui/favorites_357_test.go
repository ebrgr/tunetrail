package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/stretchr/testify/require"
)

// TestFavoriteLive357 keeps full documents and streamed replacements visually consistent.
func TestFavoriteLive357(t *testing.T) {
	s := pageStore(t)
	ctx := db.WithProfile(t.Context(), 1)
	catalog, err := feedbackview.FeedbackCatalog(ctx, s)
	require.NoError(t, err)
	for _, track := range catalog {
		if track.OccurrenceID != 1 {
			continue
		}
		f := db.RecordingFeedback{RecordingMBID: track.RecordingMBID, Score: 1, Created: 100}
		if f.RecordingMBID == "" {
			f.RecordingMSID = track.RecordingMSID
		}
		require.NoError(t, s.SetRecordingFeedback(ctx, f, false))
	}
	memkv.Store.Update("now-playing:1", func(any, bool) (any, time.Time) {
		return listening.NowPlayingEntry{TrackID: 1, StartedAt: time.Now()}, time.Now().Add(time.Minute)
	})
	t.Cleanup(func() { memkv.Store.Delete("now-playing:1") })
	h, err := NewHandler(s, Options{})
	require.NoError(t, err)
	for _, path := range []string{"/alpha", "/alpha/track/1", "/alpha?partial=playing", "/alpha/track/1?partial=playing"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-TuneTrail-Partial", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, 200, w.Code, w.Body.String())
		body := w.Body.String()
		if !strings.Contains(path, "partial") {
			body = body[strings.Index(body, `data-now-playing=`):]
		}
		marker := strings.Index(body, `class="favorite-marker"`)
		title := strings.Index(body, `class="media-title"`)
		require.GreaterOrEqual(t, marker, 0, path)
		require.Greater(t, title, marker, path)
	}
}
