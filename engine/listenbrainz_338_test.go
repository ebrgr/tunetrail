package engine

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestListenBrainz338Contract compares api.py:166, api_tools.py:544 and Listen.to_api at f332f815.
func TestListenBrainz338Contract(t *testing.T) {
	a := newProfileTestApp(t)
	const path = "/apis/listenbrainz/1/user/default/listens"
	empty := `{"payload":{"count":0,"latest_listen_ts":0,"oldest_listen_ts":0,"user_id":"default","listens":[]}}`
	require.JSONEq(t, empty, a.request("GET", path, "", "", false).Body.String())
	for i, ts := range []int64{1700000000, 1700000001, 1700000001, 1700000002} {
		w := a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", fmt.Sprintf("Song %d", i), ts), "first-key", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		// Resolve each item before the next to assign deterministic occurrence IDs.
		resolveFixtureHistory(t, a)
	}
	read := func(query, key string) map[string]any {
		t.Helper()
		w := a.request("GET", path+query, "", key, false)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		require.Contains(t, w.Header().Values("Vary"), "Authorization")
		require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
		for _, name := range []string{"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset", "X-RateLimit-Reset-In"} {
			require.NotEmpty(t, w.Header().Get(name))
		}
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return body["payload"].(map[string]any)
	}
	for _, key := range []string{"", "invalid", "second-key", "first-key"} {
		require.EqualValues(t, 4, read("", key)["count"])
	}
	for _, tc := range []struct {
		query  string
		titles []string
	}{
		{"", []string{"Song 3", "Song 2", "Song 1", "Song 0"}},
		{"?max_ts=1700000001", []string{"Song 0"}},
		{"?min_ts=1700000001", []string{"Song 3"}},
		{"?min_ts=1700000000&count=1", []string{"Song 1"}},
		{"?min_ts=1700000000&count=2", []string{"Song 2", "Song 1"}},
		{"?max_ts=1700000002&count=1", []string{"Song 2"}},
		{"?min_ts=1700000000&max_ts=1700000002", []string{"Song 2", "Song 1"}},
		{"?count=1&count=2", []string{"Song 3"}},
		{"?count=0", []string{}},
		{"?max_ts=1", []string{}},
	} {
		for range 2 {
			p := read(tc.query, "")
			require.EqualValues(t, 1700000000, p["oldest_listen_ts"])
			require.EqualValues(t, 1700000002, p["latest_listen_ts"])
			items := p["listens"].([]any)
			require.Len(t, items, len(tc.titles), tc.query)
			for i, v := range items {
				item := v.(map[string]any)
				require.Len(t, item, 5)
				require.Equal(t, "default", item["user_name"])
				require.EqualValues(t, 0, item["inserted_at"])
				meta := item["track_metadata"].(map[string]any)
				require.Equal(t, tc.titles[i], meta["track_name"])
				require.Equal(t, "Shared Artist", meta["artist_name"])
				require.Equal(t, "Shared Album", meta["release_name"])
				require.EqualValues(t, 180000, meta["additional_info"].(map[string]any)["duration_ms"])
				// Re-submit exactly the projected metadata; the derived ID must match playing_now's ACK.
				payload, _ := json.Marshal(map[string]any{"listen_type": "playing_now", "payload": []any{map[string]any{"track_metadata": meta}}})
				w := a.request("POST", "/apis/listenbrainz/1/submit-listens?return_msid=true", string(payload), "first-key", false)
				require.Equal(t, 200, w.Code, w.Body.String())
				var ack map[string]any
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ack))
				require.Equal(t, ack["recording_msid"], item["recording_msid"])
			}
		}
	}
	for _, query := range []string{"?count=-1", "?count=no", "?min_ts=", "?max_ts=bad", "?min_ts=1700000001&max_ts=1700000001", "?min_ts=1700000002&max_ts=1700000001", "?max_ts=9999999999999999999999"} {
		w := a.request("GET", path+query, "", "", false)
		require.Equal(t, 400, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"code":400`)
	}
	require.Equal(t, 200, a.request("OPTIONS", path, "", "", false).Code)
	require.Equal(t, 405, a.request("POST", path, "{}", "first-key", false).Code)
	require.Equal(t, 404, a.request("GET", "/apis/listenbrainz/1/user/missing/listens", "", "", false).Code)
	require.NoError(t, a.store.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
	for _, key := range []string{"", "invalid", "second-key"} {
		for _, cookie := range []bool{false, true} {
			w := a.request("GET", path, "", key, cookie)
			require.Equal(t, 404, w.Code)
			require.JSONEq(t, `{"code":404,"error":"Cannot find user: default"}`, w.Body.String())
		}
	}
	require.Equal(t, 404, a.request("GET", path+"?token=first-key", "", "", false).Code)
	require.EqualValues(t, 4, read("", "first-key")["count"])
	require.EqualValues(t, 0, getJSON(t, a, "/apis/listenbrainz/1/user/second/listens")["payload"].(map[string]any)["count"])
}

// TestListenBrainz338Count fixes upstream's default 25, cap 1000, and empty count fallback.
func TestListenBrainz338Count(t *testing.T) {
	a := newProfileTestApp(t)
	require.NoError(t, a.store.Exec(`INSERT INTO artists(id) VALUES(1);
 INSERT INTO artist_aliases VALUES(1,'Artist','User',1);
 INSERT INTO releases(id) VALUES(1);
 INSERT INTO release_aliases VALUES(1,'Album','User',1);
 INSERT INTO tracks(id,release_id,duration) VALUES(1,1,180);
 INSERT INTO track_aliases VALUES(1,'Song','User',1);
 INSERT INTO artist_tracks VALUES(1,1,1);
 WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1005)
 INSERT INTO listens(profile_id,track_id,listened_at) SELECT 1,1,1700000000+i FROM n;`))
	for _, tc := range []struct {
		q     string
		count int
	}{{"", 25}, {"?count=", 25}, {"?count=0", 0}, {"?count=1001", 1000}, {"?count=99999999999999999999999999999", 1000}} {
		p := getJSON(t, a, "/apis/listenbrainz/1/user/default/listens"+tc.q)["payload"].(map[string]any)
		require.EqualValues(t, tc.count, p["count"])
	}
}

// TestListenBrainz338Budget verifies history consumes the shared window and preflight is free.
func TestListenBrainz338Budget(t *testing.T) {
	a := newProfileTestApp(t)
	for range 30 {
		for _, method := range []string{"OPTIONS", "GET"} {
			w := httptest.NewRecorder()
			a.router.ServeHTTP(w, httptest.NewRequest(method, "/apis/listenbrainz/1/user/default/listens", nil))
			require.Equal(t, 200, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, httptest.NewRequest("GET", "/apis/listenbrainz/1/user/default/playing-now", nil))
	require.Equal(t, 429, w.Code)
	require.Equal(t, "0", w.Header().Get("X-RateLimit-Remaining"))
}
