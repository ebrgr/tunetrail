package engine

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestListenBrainz352SearchUsers covers the public directory contract from
// api.py: no authentication, at most ten stable matches by slug only, and
// private profiles listed by name while their data stays behind their token.
func TestListenBrainz352SearchUsers(t *testing.T) {
	a := newProfileTestApp(t)
	require.Equal(t, 200, a.request("OPTIONS", "/apis/listenbrainz/1/search/users", "", "", false).Code)

	// Missing or empty terms answer an empty directory, without credentials.
	w := a.request("GET", "/apis/listenbrainz/1/search/users", "", "", false)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"users":[]}`, w.Body.String())
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	require.JSONEq(t, `{"users":[]}`, a.request("GET", "/apis/listenbrainz/1/search/users?search_term=", "", "", false).Body.String())

	// Matching is case-insensitive and returns only user_name = slug.
	for _, term := range []string{"sec", "SEC", "SECOND"} {
		w := a.request("GET", "/apis/listenbrainz/1/search/users?search_term="+term, "", "", false)
		require.Equal(t, 200, w.Code, term)
		require.JSONEq(t, `{"users":[{"user_name":"second"}]}`, w.Body.String(), term)
	}
	w = a.request("GET", "/apis/listenbrainz/1/search/users?search_term=default", "", "", false)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"users":[{"user_name":"default"}]}`, w.Body.String())

	// LIKE wildcards in the term are literal, never patterns.
	for _, term := range []string{"sec%25nd", "se_ond", "s%25cond", "s_cond"} {
		w = a.request("GET", "/apis/listenbrainz/1/search/users?search_term="+term, "", "", false)
		require.Equal(t, 200, w.Code, term)
		require.JSONEq(t, `{"users":[]}`, w.Body.String(), term)
	}

	// The directory lists private profiles too; their data keeps the token gate.
	require.NoError(t, a.store.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=2`))
	w = a.request("GET", "/apis/listenbrainz/1/search/users?search_term=second", "", "", false)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"users":[{"user_name":"second"}]}`, w.Body.String())
	require.Equal(t, 404, a.request("GET", "/apis/listenbrainz/1/user/second/listens", "", "", false).Code)
	require.Equal(t, 404, a.request("GET", "/apis/listenbrainz/1/stats/user/second/artist-evolution-activity", "", "", false).Code)
	require.Equal(t, 200, a.request("GET", "/apis/listenbrainz/1/user/second/listens", "", "second-key", false).Code)

	// At most ten results, in stable slug order.
	for i := 1; i <= 12; i++ {
		testfixtures.Profile(t, a.store, 10+i, fmt.Sprintf("bulk-%02d", i), "Bulk", 1)
	}
	var body struct {
		Users []struct {
			UserName string `json:"user_name"`
		} `json:"users"`
	}
	w = a.request("GET", "/apis/listenbrainz/1/search/users?search_term=bulk", "", "", false)
	require.Equal(t, 200, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Users, 10)
	slugs := make([]string, 0, len(body.Users))
	for _, u := range body.Users {
		slugs = append(slugs, u.UserName)
	}
	require.True(t, sort.StringsAreSorted(slugs), "directory order must be stable")
	require.Equal(t, "bulk-01", slugs[0])
	require.Equal(t, "bulk-10", slugs[9])
}

// TestListenBrainz352ArtistEvolution covers the series envelope from
// stats_api.py: per-range time units, 204 for empty windows, and the same
// profile privacy gate as the other statistics.
func TestListenBrainz352ArtistEvolution(t *testing.T) {
	a := newProfileTestApp(t)
	base := "/apis/listenbrainz/1/stats/user/default/artist-evolution-activity"

	// OPTIONS preflight and the empty-profile 204 come before any history.
	require.Equal(t, 200, a.request("OPTIONS", base, "", "", false).Code)
	w := a.request("GET", base, "", "", false)
	require.Equal(t, 204, w.Code)
	require.Empty(t, w.Body.String())
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	require.Contains(t, w.Header().Get("Vary"), "Authorization")

	// Unknown users and ranges keep the shared 404/400 envelopes.
	require.Equal(t, 404, a.request("GET", "/apis/listenbrainz/1/stats/user/missing/artist-evolution-activity", "", "", false).Code)
	w = a.request("GET", base+"?range=decade", "", "", false)
	require.Equal(t, 400, w.Code)
	require.Contains(t, w.Body.String(), "Invalid range: decade")

	// Two listens on consecutive days drive every time unit deterministically.
	ts1 := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second).Unix()
	ts2 := time.Now().Add(-24 * time.Hour).UTC().Truncate(time.Second).Unix()
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Song A", ts1), "first-key", false).Code)
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Song B", ts2), "first-key", false).Code)
	resolveFixtureHistory(t, a)

	rows := func(t *testing.T, query string) []map[string]any {
		t.Helper()
		w := a.request("GET", base+query, "", "", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		var body struct {
			Payload struct {
				Rows []map[string]any `json:"artist_evolution_activity"`
				User string           `json:"user_id"`
			} `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "default", body.Payload.User)
		return body.Payload.Rows
	}

	// all_time counts calendar years and carries the local source marker.
	// (Across a New Year boundary the two listens may split into two rows.)
	all := rows(t, "")
	year1, year2 := strconv.Itoa(time.Unix(ts1, 0).UTC().Year()), strconv.Itoa(time.Unix(ts2, 0).UTC().Year())
	var total float64
	for _, row := range all {
		require.Contains(t, []string{year1, year2}, row["time_unit"])
		total += row["listen_count"].(float64)
	}
	require.EqualValues(t, 2, total)
	w = a.request("GET", base, "", "", false)
	require.Contains(t, w.Body.String(), `"source":"sqlite"`)
	require.Contains(t, w.Body.String(), `"range":"all_time"`)

	// The series uses the generic stats selector periods, so unit checks pin
	// timestamps inside each previous period instead of relying on the current
	// weekday: week counts weekdays, month counts month days, year counts
	// months, regardless of the date the suite runs on.
	unitRows := func(t *testing.T, rangeValue string, ts1, ts2 time.Time) map[string]int64 {
		t.Helper()
		a := newProfileTestApp(t)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Song A", ts1.Unix()), "first-key", false).Code)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Song B", ts2.Unix()), "first-key", false).Code)
		resolveFixtureHistory(t, a)
		w := a.request("GET", base+"?range="+rangeValue, "", "", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		var body struct {
			Payload struct {
				Rows []map[string]any `json:"artist_evolution_activity"`
			} `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		units := map[string]int64{}
		for _, row := range body.Payload.Rows {
			require.Equal(t, "Shared Artist", row["artist_name"])
			require.Nil(t, row["artist_mbid"])
			units[row["time_unit"].(string)] += int64(row["listen_count"].(float64))
		}
		return units
	}
	day := time.Now().UTC()
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	monday := day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	w1 := monday.AddDate(0, 0, -7).Add(time.Hour) // Monday 01:00, previous week.
	week := unitRows(t, "week", w1, w1.Add(25*time.Hour))
	require.Equal(t, int64(1), week["Monday"])
	require.Equal(t, int64(1), week["Tuesday"])

	monthStart := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	m1 := monthStart.AddDate(0, -1, 0).Add(time.Hour) // 01:00 on the first of the previous month.
	month := unitRows(t, "month", m1, m1.Add(25*time.Hour))
	require.Equal(t, int64(1), month[strconv.Itoa(m1.UTC().Day())])
	require.Equal(t, int64(1), month[strconv.Itoa(m1.Add(25*time.Hour).UTC().Day())])

	yearStart := time.Date(day.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	y1 := yearStart.AddDate(-1, 0, 0).Add(time.Hour) // 01:00 on January 1 of the previous year.
	year := unitRows(t, "year", y1, y1.Add(25*time.Hour))
	require.EqualValues(t, 2, year["January"])

	// A history outside the requested window keeps the bare 204.
	old := time.Date(2023, 3, 1, 0, 0, 0, 0, time.UTC).Unix()
	require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Song C", old), "second-key", false).Code)
	resolveFixtureHistory(t, a)
	w = a.request("GET", "/apis/listenbrainz/1/stats/user/second/artist-evolution-activity?range=this_week", "", "", false)
	require.Equal(t, 204, w.Code, w.Body.String())

	// The private-profile gate applies to the series like every statistic.
	require.NoError(t, a.store.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=2`))
	require.Equal(t, 404, a.request("GET", "/apis/listenbrainz/1/stats/user/second/artist-evolution-activity", "", "", false).Code)
	w = a.request("GET", "/apis/listenbrainz/1/stats/user/second/artist-evolution-activity", "", "second-key", false)
	require.Equal(t, 200, w.Code)
	var private struct {
		Payload struct {
			Rows []map[string]any `json:"artist_evolution_activity"`
		} `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &private))
	require.Len(t, private.Payload.Rows, 1)
	require.Equal(t, "2023", private.Payload.Rows[0]["time_unit"])
	require.Equal(t, "Shared Artist", private.Payload.Rows[0]["artist_name"])
	require.EqualValues(t, 1, private.Payload.Rows[0]["listen_count"])
}
