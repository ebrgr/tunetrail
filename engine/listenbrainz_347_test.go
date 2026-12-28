package engine

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestListenBrainz347Contract compares stats_api.py release/activity envelopes at f332f815.
func TestListenBrainz347Contract(t *testing.T) {
	a := newProfileTestApp(t)
	base := "/apis/listenbrainz/1/stats/user/default/"
	for _, route := range []string{"releases", "listening-activity"} {
		w := a.request("GET", base+route, "", "", false)
		require.Equal(t, 204, w.Code, w.Body.String())
		require.Empty(t, w.Body.String())
		require.Equal(t, 200, a.request("OPTIONS", base+route, "", "", false).Code)
	}
	ts := time.Now().Add(-48 * time.Hour).Unix()
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Album song", ts), "first-key", false).Code)
	resolveFixtureHistory(t, a)
	for _, route := range []string{"releases", "listening-activity"} {
		for _, key := range []string{"", "invalid", "second-key", "first-key"} {
			w := a.request("GET", base+route, "", key, false)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
			require.Contains(t, w.Header().Get("Vary"), "Authorization")
			require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
			var body struct{ Payload map[string]any }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, "sqlite", body.Payload["source"])
			require.Equal(t, "default", body.Payload["user_id"])
			if route == "releases" {
				require.EqualValues(t, 1, body.Payload["total_release_count"])
				require.EqualValues(t, 1, body.Payload["count"])
				require.Contains(t, body.Payload["releases"].([]any)[0].(map[string]any), "artist_mbids")
			} else {
				require.NotContains(t, body.Payload, "count")
				item := body.Payload["listening_activity"].([]any)[0].(map[string]any)
				require.EqualValues(t, 1, item["listen_count"])
				require.Equal(t, fmt.Sprint(time.Unix(ts, 0).UTC().Year()), item["time_range"])
			}
		}
		for _, r := range []string{"all_time", "week", "this_week", "month", "this_month", "quarter", "half_yearly", "year", "this_year"} {
			w := a.request("GET", base+route+"?range="+r, "", "", false)
			require.Contains(t, []int{200, 204}, w.Code, w.Body.String())
		}
		require.Equal(t, 400, a.request("GET", base+route+"?range=bad", "", "", false).Code)
	}
	// Release pagination retains totals and follows the first repeated parameter.
	for _, query := range []string{"count=1001", "count=99999999999999999999", "count=1&count=-1"} {
		w := a.request("GET", base+"releases?"+query, "", "", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"count":1`)
	}
	activity := a.request("GET", base+"listening-activity?range=this_year", "", "", false)
	require.Equal(t, 200, activity.Code, activity.Body.String())
	var filled struct {
		Payload struct {
			Items []struct {
				From  int64 `json:"from_ts"`
				To    int64 `json:"to_ts"`
				Count int64 `json:"listen_count"`
			} `json:"listening_activity"`
		}
	}
	require.NoError(t, json.Unmarshal(activity.Body.Bytes(), &filled))
	var sum int64
	zeros := 0
	for i, item := range filled.Payload.Items {
		sum += item.Count
		if item.Count == 0 {
			zeros++
		}
		require.Greater(t, item.To, item.From)
		if i > 0 {
			require.Equal(t, filled.Payload.Items[i-1].To+1, item.From)
		}
	}
	require.EqualValues(t, 1, sum)
	require.Positive(t, zeros)
	for _, query := range []string{"count=0", "offset=1", "offset=99999999999999999999999999999"} {
		w := a.request("GET", base+"releases?"+query, "", "", false)
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), `"releases":[]`)
	}
	require.Equal(t, 400, a.request("GET", base+"releases?count=-1", "", "", false).Code)
	require.Equal(t, 400, a.request("GET", base+"releases?offset=bad", "", "", false).Code)
	// Activity intentionally ignores pagination, even invalid values, like the upstream handler.
	w := a.request("GET", base+"listening-activity?count=bad&offset=-1", "", "", false)
	require.Equal(t, 200, w.Code)
	p, err := a.store.GetListeningProfileByID(t.Context(), 1)
	require.NoError(t, err)
	private := true
	require.NoError(t, a.store.UpdateListeningProfile(t.Context(), p.ID, p.DisplayName, nil, &private))
	for _, route := range []string{"releases", "listening-activity"} {
		for _, key := range []string{"", "invalid", "second-key"} {
			require.Equal(t, 404, a.request("GET", base+route, "", key, true).Code)
		}
		require.Equal(t, 200, a.request("GET", base+route, "", "first-key", false).Code)
	}
	// Undated legacy events never manufacture an activity bucket or a ranked album.
	require.NoError(t, a.store.Exec("UPDATE listens SET listened_at=0"))
	for _, route := range []string{"releases", "listening-activity"} {
		require.Equal(t, 204, a.request("GET", base+route, "", "first-key", false).Code)
	}
}

// TestListenBrainz347Budget verifies both new routes share the existing read budget.
func TestListenBrainz347Budget(t *testing.T) {
	a := newProfileTestApp(t)
	paths := []string{"/apis/listenbrainz/1/stats/user/default/releases", "/apis/listenbrainz/1/stats/user/default/listening-activity"}
	for i := range 32 {
		path := paths[i%2]
		preflight := httptest.NewRecorder()
		a.router.ServeHTTP(preflight, httptest.NewRequest("OPTIONS", path, nil))
		require.Equal(t, 200, preflight.Code)
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		want := 204
		if i >= 30 {
			want = 429
		}
		require.Equal(t, want, w.Code, w.Body.String())
		for _, name := range []string{"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset", "X-RateLimit-Reset-In"} {
			require.NotEmpty(t, w.Header().Get(name))
		}
	}
}
