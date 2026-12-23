package webui

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

func TestShareReuseMatchesUncached61(t *testing.T) {
	s := extrasStore367(t)
	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	options := Options{
		Now:       func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) },
		Languages: catalog,
	}
	reused, err := NewHandler(s, options)
	require.NoError(t, err)
	uncached, err := NewHandler(uncachedStore56{s}, options)
	require.NoError(t, err)

	for _, period := range []string{"", "&month=2", "&set=recut", "&month=2&set=recut"} {
		for _, format := range []string{"", "&format=stories"} {
			path := "/alpha/rewind/share?year=2026&tz=UTC" + period + format
			want := pageRequest(uncached, path)
			require.Equal(t, http.StatusOK, want.Code, path)
			for range 2 {
				got := pageRequest(reused, path)
				require.Equal(t, want.Code, got.Code, path)
				require.Equal(t, want.Body.String(), got.Body.String(), path)
			}
			for _, image := range links(shareImage, want.Body.String()) {
				a, b := pageRequest(reused, image), pageRequest(uncached, image)
				require.Equal(t, http.StatusOK, a.Code, image)
				require.Equal(t, a.Code, b.Code, image)
				require.Equal(t, a.Header(), b.Header(), image)
				require.True(t, bytes.Equal(a.Body.Bytes(), b.Body.Bytes()), "PNG differs for %s", image)
			}
		}
	}
}

func TestShareReuseFollowsWritesAndClock61(t *testing.T) {
	s := shareStore(t)
	now := time.Date(2026, 5, 27, 12, 0, 0, 0, time.UTC)
	options := Options{Now: func() time.Time { return now }, Sessions: s}
	reused, err := NewHandler(s, options)
	require.NoError(t, err)
	uncached, err := NewHandler(uncachedStore56{s}, options)
	require.NoError(t, err)
	_, err = s.SaveUser(t.Context(), db.SaveUserOpts{Username: "viewer", Password: "test-password", Role: models.UserRole("admin")})
	require.NoError(t, err)
	session, err := admin.Login(t.Context(), s, "viewer", "test-password", false)
	require.NoError(t, err)

	const path = "/alpha/rewind/share?year=2026&month=5&tz=UTC"
	same := func(path string, cookie *http.Cookie, status int) string {
		t.Helper()
		get := func(h *Pages) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, path, nil)
			if cookie != nil {
				r.AddCookie(cookie)
			}
			h.ServeHTTP(w, r)
			require.Equal(t, status, w.Code, path)
			return w
		}
		got, want := get(reused), get(uncached)
		require.Equal(t, want.Body.String(), got.Body.String(), path)
		return got.Body.String()
	}
	before := same(path, nil, http.StatusOK)
	testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: 2, Time: now.Add(-time.Minute)})
	after := same(path, nil, http.StatusOK)
	require.NotEqual(t, links(shareAlt, before), links(shareAlt, after))

	// A future listen enters the open period when the clock reaches it, without another write.
	future := now.Add(time.Minute)
	testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: 3, Time: future})
	require.Equal(t, links(shareAlt, after), links(shareAlt, same(path, nil, http.StatusOK)))
	now = future
	require.NotEqual(t, links(shareAlt, after), links(shareAlt, same(path, nil, http.StatusOK)))

	// Presentation and access still use the current profile and request.
	require.NoError(t, s.Exec(`UPDATE track_aliases SET alias='New track name' WHERE track_id=2`))
	changed := same(path, nil, http.StatusOK)
	require.Contains(t, changed, "New track name")
	same("/beta/rewind/share?year=2026&month=5&tz=Asia%2FTokyo", nil, http.StatusOK)
	require.NoError(t, s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
	same(path, nil, http.StatusNotFound)
	same(path, &http.Cookie{Name: "tunetrail_session", Value: session.ID.String()}, http.StatusOK)
	same(path, nil, http.StatusNotFound)

	var event string
	require.NoError(t, s.QueryRow(`SELECT event_id FROM listens WHERE profile_id=1 AND listened_at=?`, future.Unix()).Scan(&event))
	require.NoError(t, s.DeleteListenEvent(db.WithProfile(t.Context(), 1), event))
	updated := same(path, &http.Cookie{Name: "tunetrail_session", Value: session.ID.String()}, http.StatusOK)
	require.NotEqual(t, links(shareAlt, changed), links(shareAlt, updated))
}
