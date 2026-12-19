package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestListenBrainz321Validate compares api.py:481 at f332f815, including literal-space header precedence.
func TestListenBrainz321Validate(t *testing.T) {
	a := newProfileTestApp(t)
	for _, tc := range []struct {
		query, header string
		code          int
		body          string
	}{
		{"?token=first-key", "", 200, `{"code":200,"message":"Token valid.","valid":true,"user_name":"default"}`},
		{"?token=bad", "", 200, `{"code":200,"message":"Token invalid.","valid":false}`},
		{"?token=bad", "Token first-key", 200, `{"code":200,"message":"Token valid.","valid":true,"user_name":"default"}`},
		{"?token=first-key", "Bearer bad", 200, `{"code":200,"message":"Token valid.","valid":true,"user_name":"default"}`},
		{"?token=first-key", "Token  first-key", 400, `{"code":400,"error":"You need to provide an Authorization token."}`},
		{"?token=first-key&token=bad", "", 200, `{"code":200,"message":"Token valid.","valid":true,"user_name":"default"}`},
		{"", "", 400, `{"code":400,"error":"You need to provide an Authorization token."}`},
	} {
		r := httptest.NewRequest("GET", "/apis/listenbrainz/1/validate-token"+tc.query, nil)
		if tc.header != "" {
			r.Header.Set("Authorization", tc.header)
		}
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		require.Equal(t, tc.code, w.Code, w.Body.String())
		require.JSONEq(t, tc.body, w.Body.String())
		require.Equal(t, "application/json", w.Header().Get("Content-Type"))
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	}
	// Exercise both production request loggers around the real handler, on success and error.
	var output bytes.Buffer
	log := zerolog.New(&output).Level(zerolog.DebugLevel)
	handler := middleware.Logger(&log)(middleware.ListenBrainzRequests(a.router))
	for _, query := range []string{"token=first-key&private-note=secret-note", "token=query-secret", "token=&private-note=secret-note"} {
		r := httptest.NewRequest("GET", "/apis/listenbrainz/1/validate-token?"+query, nil)
		r.Header.Set("Authorization", "Bearer header-secret")
		handler.ServeHTTP(httptest.NewRecorder(), r)
	}
	require.Contains(t, output.String(), "/apis/listenbrainz/1/validate-token")
	for _, secret := range []string{"first-key", "query-secret", "header-secret", "secret-note", "private-note", "?token", "token="} {
		require.NotContains(t, output.String(), secret)
	}
}

// TestListenBrainz321Protocol compares crossdomain, errors.py and the route
// decorators at f332f815, including the ISSUE-352 routes that close the family.
func TestListenBrainz321Protocol(t *testing.T) {
	a := newProfileTestApp(t)
	paths := []string{"submit-listens", "validate-token", "user/default/listen-count", "user/default/playing-now", "user/default/listens", "stats/user/default/artists", "stats/user/default/recordings", "stats/user/default/artist-evolution-activity", "stats/user/default/daily-activity", "stats/user/default/genre-activity", "search/users"}
	for _, path := range paths {
		r := httptest.NewRequest("OPTIONS", "/apis/listenbrainz/1/"+path, nil)
		r.Header.Set("Origin", "https://fictional.example")
		r.Header.Set("Access-Control-Request-Method", "POST")
		r.Header.Set("Access-Control-Request-Headers", "Authorization, Content-Type")
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		require.Equal(t, 200, w.Code, path)
		require.Empty(t, w.Body.String())
		require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
		require.Equal(t, "21600", w.Header().Get("Access-Control-Max-Age"))
		require.Equal(t, "Authorization, Content-Type", w.Header().Get("Access-Control-Allow-Headers"))
		require.Contains(t, w.Header().Get("Access-Control-Allow-Methods"), "OPTIONS")
	}
	for _, tc := range []struct {
		method, path, body string
		code               int
		message            string
	}{
		{"POST", "submit-listens", `{}`, 401, "You need to provide an Authorization header."},
		{"GET", "user/missing/listen-count", "", 404, "Cannot find user: missing"},
		{"GET", "stats/user/default/artists?range=bad", "", 400, "Invalid range: bad"},
		{"GET", "stats/user/default/recordings?count=-1", "", 400, "'count' should be a non-negative integer"},
		{"GET", "submit-listens", "", 405, "Method Not Allowed"},
		{"GET", "user/default/listens?count=-1", "", 400, "Number of items requested should be positive"},
	} {
		w := a.request(tc.method, "/apis/listenbrainz/1/"+tc.path, tc.body, "", false)
		require.Equal(t, tc.code, w.Code, w.Body.String())
		require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
		expected, _ := json.Marshal(map[string]any{"code": tc.code, "error": tc.message})
		require.JSONEq(t, string(expected), w.Body.String())
	}
}

// TestListenBrainz321Submit fixes fictitious request/ACK examples and the exact upstream raw-body limit.
func TestListenBrainz321Submit(t *testing.T) {
	a := newProfileTestApp(t)
	ts := time.Now().Add(-time.Hour).Unix()
	for _, kind := range []string{"single", "import"} {
		w := a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody(kind, "Fictional song", ts), "first-key", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.JSONEq(t, `{"status":"ok"}`, w.Body.String())
	}
	for _, size := range []int{10240000, 10240001} {
		// Whitespace is still part of the raw JSON document, not just its decoded payload.
		body := strings.Repeat(" ", size-2) + "{}"
		w := a.request("POST", "/apis/listenbrainz/1/submit-listens", body, "first-key", false)
		require.Equal(t, 400, w.Code, w.Body.String())
		if size > 10240000 {
			require.JSONEq(t, `{"code":400,"error":"Payload too large. Payload cannot exceed 10240000 bytes"}`, w.Body.String())
		} else {
			require.NotContains(t, w.Body.String(), "Payload too large")
		}
	}
}

// TestListenBrainz321Reads checks count, snapshot bounds, 204 and nullable metadata against api.py/stats_api.py.
func TestListenBrainz321Reads(t *testing.T) {
	a := newProfileTestApp(t)
	for _, entity := range []string{"artists", "recordings"} {
		w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/"+entity, "", "", false)
		require.Equal(t, 204, w.Code, w.Body.String())
		require.Empty(t, w.Body.String())
	}
	ts := time.Now().Add(-time.Hour).Unix()
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Fictional song", ts), "first-key", false).Code)
	resolveFixtureHistory(t, a)
	// Undated local history remains available to web consumers, outside the LB timestamped snapshot.
	require.NoError(t, a.store.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) SELECT 1,track_id,0 FROM listens WHERE profile_id=1 LIMIT 1`))
	w := a.request("GET", "/apis/listenbrainz/1/user/default/listen-count", "", "second-key", false)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"payload":{"count":1}}`, w.Body.String())
	legacy, err := a.store.ProfileListenCount(context.Background(), 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, legacy)
	for _, entity := range []string{"artists", "recordings"} {
		for _, query := range []string{"count=1001", "count=9999999999999999999999999", "count=0", "offset=10001", "offset=9999999999999999999999999", "count=1&count=-1"} {
			w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/"+entity+"?"+query, "", "second-key", false)
			require.Equal(t, 200, w.Code, w.Body.String())
			var body struct {
				Payload map[string]any `json:"payload"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, float64(1009843200), body.Payload["from_ts"])
			require.Equal(t, "sqlite", body.Payload["source"])
			require.LessOrEqual(t, body.Payload["last_updated"].(float64), float64(time.Now().Unix()))
			require.Equal(t, "default", body.Payload["user_id"])
			items := body.Payload[entity].([]any)
			if query == "count=0" || strings.HasPrefix(query, "offset=") {
				require.Empty(t, items)
			} else {
				require.Len(t, items, 1)
				item := items[0].(map[string]any)
				require.Equal(t, float64(1), item["listen_count"])
				if entity == "artists" {
					require.Contains(t, item, "artist_mbid")
				} else {
					require.Equal(t, "Fictional song", item["track_name"])
					for _, field := range []string{"recording_mbid", "release_mbid", "artist_mbids", "caa_id", "caa_release_mbid", "artists"} {
						require.Contains(t, item, field)
					}
				}
			}
		}
	}
}

// TestListenBrainz321CountCap proves the cap on a real ranking larger than a response page.
func TestListenBrainz321CountCap(t *testing.T) {
	a := newProfileTestApp(t)
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Fictional song", 1700000000), "first-key", false).Code)
	resolveFixtureHistory(t, a)
	require.NoError(t, a.store.Exec(`WITH RECURSIVE n(id) AS (SELECT 10 UNION ALL SELECT id+1 FROM n WHERE id<1011) INSERT INTO artists(id) SELECT id FROM n;
  INSERT INTO artist_aliases SELECT id,'Fictional artist '||id,'User',1 FROM artists WHERE id>=10;
  INSERT INTO artist_tracks SELECT id,(SELECT track_id FROM listens WHERE profile_id=1 LIMIT 1),0 FROM artists WHERE id>=10;`))
	w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/artists?count=1001", "", "", false)
	require.Equal(t, 200, w.Code, w.Body.String())
	var body struct {
		Payload struct {
			Count   int   `json:"count"`
			Total   int   `json:"total_artist_count"`
			Artists []any `json:"artists"`
		} `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, 1000, body.Payload.Count)
	require.Len(t, body.Payload.Artists, 1000)
	require.Greater(t, body.Payload.Total, 1000)
}

// TestListenBrainz321SupportedSubmissionShapes replays the pinned Navidrome/Jellyfin adapters without real accounts.
func TestListenBrainz321SupportedSubmissionShapes(t *testing.T) {
	for _, client := range []struct{ name, info string }{
		{"Navidrome", `"duration_ms":180000,"artist_names":["Fictional artist"],"artist_mbids":[""],"submission_client":"navidrome","tracknumber":"1"`},
		{"Jellyfin", `"duration_ms":180000,"submission_client":"Jellyfin","tracknumber":1`},
	} {
		t.Run(client.name, func(t *testing.T) {
			a := newProfileTestApp(t)
			body := `{"listen_type":"single","payload":[{"listened_at":1700000000,"track_metadata":{"artist_name":"Fictional artist","track_name":"Fictional song","release_name":"Fictional album","additional_info":{` + client.info + `}}}]}`
			request := httptest.NewRequest("POST", "/apis/listenbrainz/1/submit-listens", strings.NewReader(body))
			request.Header.Set("Authorization", "token first-key")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			a.router.ServeHTTP(response, request)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.JSONEq(t, `{"status":"ok"}`, response.Body.String())
			resolveFixtureHistory(t, a)
			// The two key-scoped TuneTrail reads work even with several profiles.
			for _, path := range []string{"/apis/tunetrail/v1/stats", "/apis/tunetrail/v1/listens"} {
				response := a.request("GET", path, "", "first-key", false)
				require.Equal(t, 200, response.Code, response.Body.String())
			}
		})
	}
}
