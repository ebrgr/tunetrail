package engine

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestStats339Contract preserves key-scoped dashboard counts and legacy resolution.
func TestStats339Contract(t *testing.T) {
	a := newProfileTestApp(t)
	const path = "/apis/tunetrail/v1/stats"
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Fictional 339", 1700000000), "first-key", false).Code)
	resolveFixtureHistory(t, a)
	private := true
	p, err := a.store.GetListeningProfileByID(context.Background(), 1)
	require.NoError(t, err)
	require.NoError(t, a.store.UpdateListeningProfile(context.Background(), p.ID, p.DisplayName, nil, &private))
	for _, tc := range []struct {
		key   string
		count int
	}{
		{"first-key", 1}, {"phone-key", 1}, {"second-key", 0},
	} {
		for _, query := range []string{"", "?period=all_time", "?period=invalid"} {
			w := a.request("GET", path+query, "", tc.key, false)
			require.Equal(t, 200, w.Code, w.Body.String())
			var body map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Len(t, body, 10)
			if query != "?period=invalid" {
				require.Equal(t, float64(tc.count), body["listen_count"], tc.key+query)
			}
			for _, field := range []string{"track_count", "album_count", "artist_count", "minutes_listened", "days_active", "longest_streak", "avg_daily_plays", "tracks_per_artist", "albums_per_artist"} {
				require.Contains(t, body, field)
			}
			legacy := a.request("GET", "/apis/tunetrail/v1/profiles/"+map[string]string{"first-key": "default", "phone-key": "default", "second-key": "second"}[tc.key]+"/stats"+query, "", "", true)
			require.JSONEq(t, legacy.Body.String(), w.Body.String())
			require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
			require.Contains(t, w.Header().Values("Vary"), "Authorization")
			require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
			for _, name := range []string{"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset", "X-RateLimit-Reset-In"} {
				require.NotEmpty(t, w.Header().Get(name))
			}
		}
	}
	for _, cookie := range []bool{false, true} {
		w := a.request("GET", path, "", "invalid", cookie)
		require.Equal(t, 401, w.Code)
		require.JSONEq(t, `{"code":401,"error":"invalid API key"}`, w.Body.String())
	}
	w := a.request("GET", path+"?token=first-key", "", "", false)
	require.Equal(t, 409, w.Code)
	require.JSONEq(t, `{"code":409,"error":"select an explicit profile"}`, w.Body.String())
	// The second legacy read has no new code field or protocol headers.
	w = a.request("GET", "/apis/tunetrail/v1/listens", "", "invalid", false)
	require.JSONEq(t, `{"error":"invalid API key"}`, w.Body.String())
	require.Empty(t, w.Header().Get("X-RateLimit-Limit"))
}

// TestStats339AdvisoryBudget prevents a new throttle or consumption of the LB budget.
func TestStats339AdvisoryBudget(t *testing.T) {
	a := newProfileTestApp(t)
	for range 35 {
		r := httptest.NewRequest("GET", "/apis/tunetrail/v1/stats", nil)
		r.RemoteAddr = "192.0.2.39:1234"
		r.Header.Set("Authorization", "Token first-key")
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		require.Equal(t, 200, w.Code)
	}
	r := httptest.NewRequest("GET", "/apis/listenbrainz/1/user/default/listen-count", nil)
	r.RemoteAddr = "192.0.2.39:1234"
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, "29", w.Header().Get("X-RateLimit-Remaining"))
	r = httptest.NewRequest("OPTIONS", "/apis/tunetrail/v1/stats", nil)
	r.Header.Set("Origin", "https://dashboard.example")
	r.Header.Set("Access-Control-Request-Method", "GET")
	r.Header.Set("Access-Control-Request-Headers", "Authorization")
	w = httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, 200, w.Code)
	require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	require.Empty(t, w.Header().Get("X-RateLimit-Remaining"))
}

// TestStats339LegacyFallback keeps public, private and session behavior without a header.
func TestStats339LegacyFallback(t *testing.T) {
	a := newProfileTestApp(t)
	require.NoError(t, a.store.Exec("DELETE FROM listening_profiles WHERE slug='empty'"))
	require.NoError(t, a.store.Exec("DELETE FROM listening_profiles WHERE slug='second'"))
	require.Equal(t, 200, a.request("GET", "/apis/tunetrail/v1/stats", "", "", false).Code)
	private := true
	p, err := a.store.GetListeningProfileByID(context.Background(), 1)
	require.NoError(t, err)
	require.NoError(t, a.store.UpdateListeningProfile(context.Background(), p.ID, p.DisplayName, nil, &private))
	w := a.request("GET", "/apis/tunetrail/v1/stats", "", "", false)
	require.Equal(t, 404, w.Code)
	require.JSONEq(t, `{"code":404,"error":"not found"}`, w.Body.String())
	require.Equal(t, 200, a.request("GET", "/apis/tunetrail/v1/stats", "", "", true).Code)
	for _, values := range [][]string{{""}, {"Bearer first-key"}, {"Token"}, {"Token first-key", "Token second-key"}} {
		r := httptest.NewRequest("GET", "/apis/tunetrail/v1/stats", nil)
		for _, v := range values {
			r.Header.Add("Authorization", v)
		}
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		require.Equal(t, 401, w.Code)
		require.JSONEq(t, `{"code":401,"error":"invalid API key"}`, w.Body.String())
	}
	// Removing one consumer's credential leaves the other credential valid.
	require.NoError(t, a.store.Exec("DELETE FROM api_keys WHERE key='first-key'"))
	require.Equal(t, 401, a.request("GET", "/apis/tunetrail/v1/stats", "", "first-key", false).Code)
	require.Equal(t, 200, a.request("GET", "/apis/tunetrail/v1/stats", "", "phone-key", false).Code)
}
