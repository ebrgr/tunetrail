package webui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestFavoritesAccount310 keeps complete navigation and refuses account prefetch before dispatch.
func TestFavoritesAccount310(t *testing.T) {
	store := pageStore(t)
	_, err := store.SaveUser(t.Context(), db.SaveUserOpts{Username: "favorites-admin", Password: "fictional-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	session, err := admin.Login(t.Context(), store, "favorites-admin", "fictional-password", false)
	require.NoError(t, err)
	h, err := NewHandler(store, Options{Sessions: store, Now: func() time.Time { return time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC) }})
	require.NoError(t, err)
	for _, prefetch := range []bool{false, true} {
		r := httptest.NewRequest("GET", "http://koito.test/alpha/favorites", nil)
		r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: session.ID.String()})
		r.AddCookie(&http.Cookie{Name: "tunetrail-weekstart", Value: "1"})
		if prefetch {
			r.Header.Set("Sec-Purpose", "prefetch")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if prefetch {
			require.Equal(t, 204, w.Code)
			require.Empty(t, w.Body.String())
			continue
		}
		require.Equal(t, 200, w.Code, w.Body.String())
		for _, text := range []string{"/admin/sign-out", `data-dialog="profiles-dialog"`, `popovertarget="theme-panel"`, `data-week-start="1"`, `href="/beta"`} {
			require.Contains(t, w.Body.String(), text)
		}
	}
}

type failedFeedback310 struct {
	ReadStore
	db.FeedbackStore
}

// RecordingFeedback simulates unavailable optional markers independently of listening reads.
func (failedFeedback310) RecordingFeedback(context.Context) ([]db.RecordingFeedback, error) {
	return nil, errors.New("fixture feedback unavailable")
}

// TestFavoriteMarkerFailure310 preserves a successful listening document on marker failure.
func TestFavoriteMarkerFailure310(t *testing.T) {
	store := pageStore(t)
	h, err := NewHandler(failedFeedback310{ReadStore: store, FeedbackStore: store}, Options{Now: func() time.Time { return time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC) }})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://koito.test/alpha?period=all_time&tz=UTC", nil))
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `data-section="home"`)
	require.NotContains(t, w.Body.String(), `aria-label="Favorite"`)
}
