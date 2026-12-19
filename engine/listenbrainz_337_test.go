package engine

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/stretchr/testify/require"
)

// TestListenBrainz337Contract fixes api.py:230 and listen.py NowPlayingListen.to_api at f332f815.
func TestListenBrainz337Contract(t *testing.T) {
	a := newProfileTestApp(t)
	const path = "/apis/listenbrainz/1/user/default/playing-now"
	w := a.request("GET", path, "", "", false)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"payload":{"count":0,"user_id":"default","playing_now":true,"listens":[]}}`, w.Body.String())
	w = a.request("POST", "/apis/listenbrainz/1/submit-listens", playingBody189("Song 337", 0, 180), "first-key", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	for _, key := range []string{"", "first-key", "second-key", "invalid"} {
		w = a.request("GET", path, "", key, false)
		require.Equal(t, 200, w.Code, w.Body.String())
		// The submitted track_metadata echoes verbatim; artist_names completes
		// from the resolved catalog because the client did not send it.
		require.JSONEq(t, `{"payload":{"count":1,"user_id":"default","playing_now":true,"listens":[{"user_name":"default","playing_now":true,"track_metadata":{"artist_name":"Artist 189","track_name":"Song 337","release_name":"Album 189","additional_info":{"duration":180,"artist_names":["Artist 189"]}}}]}}`, w.Body.String())
		require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
		for _, name := range []string{"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset", "X-RateLimit-Reset-In"} {
			require.NotEmpty(t, w.Header().Get(name), name)
		}
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		require.Contains(t, w.Header().Values("Vary"), "Authorization")
	}
	// A different profile's cache cannot appear in the requested profile.
	require.JSONEq(t, `{"payload":{"count":0,"user_id":"second","playing_now":true,"listens":[]}}`, a.request("GET", "/apis/listenbrainz/1/user/second/playing-now", "", "first-key", false).Body.String())
	private := true
	p, err := a.store.GetListeningProfileByID(context.Background(), 1)
	require.NoError(t, err)
	require.NoError(t, a.store.UpdateListeningProfile(context.Background(), p.ID, p.DisplayName, nil, &private))
	for _, key := range []string{"", "second-key", "invalid"} {
		for _, cookie := range []bool{false, true} {
			w = a.request("GET", path, "", key, cookie)
			require.Equal(t, 404, w.Code)
			require.JSONEq(t, `{"code":404,"error":"Cannot find user: default"}`, w.Body.String())
		}
	}
	require.Equal(t, 200, a.request("GET", path, "", "first-key", false).Code)
	require.Equal(t, 404, a.request("GET", path+"?token=first-key", "", "", false).Code)
	require.Equal(t, 404, a.request("GET", "/apis/listenbrainz/1/user/missing/playing-now", "", "first-key", false).Code)
	require.Equal(t, 200, a.request("OPTIONS", path, "", "", false).Code)
	require.Equal(t, 405, a.request("POST", path, "{}", "first-key", false).Code)
	// Invalid transient state fails with the shared JSON error envelope.
	memkv.Store.Set("now-playing:1", "invalid")
	w = a.request("GET", path, "", "first-key", false)
	require.Equal(t, 503, w.Code)
	require.JSONEq(t, `{"code":503,"error":"Cannot fetch user playing now right now."}`, w.Body.String())
	// Simulate a removed catalog target: the existing reader clears the stale entry.
	memkv.Store.Set("now-playing:1", listening.NowPlayingEntry{TrackID: 2147483647})
	w = a.request("GET", path, "", "first-key", false)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"payload":{"count":0,"user_id":"default","playing_now":true,"listens":[]}}`, w.Body.String())
	for _, table := range []string{"listens", "ingest_events", "outbox"} {
		n, err := a.store.Count("SELECT count(*) FROM " + table)
		require.NoError(t, err)
		require.Zero(t, n)
	}
}

// TestListenBrainz337Budget verifies GET shares the existing rate window while OPTIONS is free.
func TestListenBrainz337Budget(t *testing.T) {
	a := newProfileTestApp(t)
	const path = "/apis/listenbrainz/1/user/default/playing-now"
	for i := 0; i < 30; i++ {
		for _, method := range []string{"OPTIONS", "GET"} {
			r := httptest.NewRequest(method, path, nil)
			w := httptest.NewRecorder()
			a.router.ServeHTTP(w, r)
			require.Equal(t, 200, w.Code, w.Body.String())
			if method == "GET" {
				require.Equal(t, "30", w.Header().Get("X-RateLimit-Limit"))
			}
		}
	}
	// A count request from the same IP consumes the same exhausted budget.
	r := httptest.NewRequest("GET", "/apis/listenbrainz/1/user/default/listen-count", nil)
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, 429, w.Code)
	require.Equal(t, "0", w.Header().Get("X-RateLimit-Remaining"))
	require.Contains(t, w.Body.String(), `"code":429`)
}
