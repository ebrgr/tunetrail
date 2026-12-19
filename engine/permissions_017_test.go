package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type failedSessionStore struct{ db.UserStore }

// GetUserBySession injects an infrastructure error without a real database failure.
func (s failedSessionStore) GetUserBySession(context.Context, uuid.UUID) (*models.User, error) {
	return nil, errors.New("private session store failure")
}

// TestSessionStoreFailureIsNotReportedAsInvalidOrSuccessful ensures failures stay private.
func TestSessionStoreFailureIsNotReportedAsInvalidOrSuccessful(t *testing.T) {
	store := failedSessionStore{}
	handler := middleware.RequireAdmin(store)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected authorization") }))
	r := httptest.NewRequest("PUT", "http://koito.test/apis/tunetrail/v1/profiles/default/relay/permissions", nil)
	r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: uuid.NewString()})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	require.Equal(t, 500, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.NotContains(t, w.Body.String(), "private session store failure")
	require.Empty(t, w.Header().Values("Set-Cookie"))

}

// TestCrossOriginRejectionIsNotCached checks the outer JSON middleware's error response.
func TestCrossOriginRejectionIsNotCached(t *testing.T) {
	a := newProfileTestApp(t)
	r := httptest.NewRequest("POST", "http://koito.test/admin/login", strings.NewReader("{}"))
	r.Header.Set("Origin", "https://evil.invalid")
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}
