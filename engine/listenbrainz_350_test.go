package engine

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// listenBodyRelease submits one listen under an explicit release name, so
// genre fixtures can pin release-scoped metadata per track.
func listenBodyRelease(track, release string, ts int64) string {
	return fmt.Sprintf(`{"listen_type":"single","payload":[{"listened_at":%d,"track_metadata":{"artist_name":"Shared Artist","release_name":%q,"track_name":%q,"additional_info":{"duration":180}}}]}`, ts, release, track)
}

// occurrenceIDs350 returns the occurrence ids of a profile's listens in
// chronological order; each listen owns one occurrence row.
func occurrenceIDs350(t *testing.T, a *profileTestApp, profile int32) []int64 {
	t.Helper()
	total, err := a.store.Count(`SELECT count(*) FROM listens WHERE profile_id=?`, profile)
	require.NoError(t, err)
	var ids []int64
	for i := range total {
		var id int64
		require.NoError(t, a.store.QueryRow(`SELECT track_id FROM listens WHERE profile_id=? ORDER BY listened_at LIMIT 1 OFFSET ?`, profile, i).Scan(&id))
		ids = append(ids, id)
	}
	return ids
}

// insertGenre350 stores one profile-scoped genre observation at the given
// entity scope, the same tables the enrichment pipeline and manual review use.
func insertGenre350(t *testing.T, a *profileTestApp, profile int32, scope string, id int64, source, value string) {
	t.Helper()
	column := map[string]string{"occurrence": "occurrence_id", "release": "release_id", "artist": "artist_id"}[scope]
	require.NotEmpty(t, column)
	require.NoError(t, a.store.Exec(fmt.Sprintf(`INSERT INTO descriptive_metadata(profile_id,%s,source_id,kind,value,observed_at)
		SELECT ?,?,(SELECT id FROM metadata_sources WHERE source=? ORDER BY id LIMIT 1),'genre',?,'2026-01-01T00:00:00Z'`, column), profile, id, source, value))
}

// seedGenreSources350 registers the fixture metadata sources once per app.
func seedGenreSources350(t *testing.T, a *profileTestApp) {
	t.Helper()
	require.NoError(t, a.store.Exec(`INSERT OR IGNORE INTO metadata_sources(source,instance) VALUES
		('navidrome-subsonic','fixture'),('musicbrainz','fixture'),('manual','local')`))
}

// TestListenBrainz350DailyActivity covers the upstream daily-activity grid:
// the full Monday-first 7x24 UTC matrix with zero-filled cells, the ranking
// calendar periods, ignored count/offset, and the shared privacy gate.
func TestListenBrainz350DailyActivity(t *testing.T) {
	// tsA/tsB always sit in the past, inside the previous calendar week.
	day := time.Now().UTC()
	day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	monday := day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	tsA := monday.AddDate(0, 0, -7).Add(30 * time.Minute) // Monday 00:30, previous week.
	tsB := monday.Add(-time.Second)                       // Sunday 23:59:59, previous week.
	tsC := monday.AddDate(0, 0, -7).Add(-time.Hour)       // Sunday 23:00, week before last.

	days := func(t *testing.T, body string) map[string]any {
		t.Helper()
		var parsed struct {
			Payload struct {
				Daily map[string]any `json:"daily_activity"`
			} `json:"payload"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &parsed))
		require.NotNil(t, parsed.Payload.Daily)
		return parsed.Payload.Daily
	}
	sumGrid := func(t *testing.T, grid map[string]any) float64 {
		t.Helper()
		var sum float64
		for _, value := range grid {
			for _, cell := range value.([]any) {
				sum += cell.(map[string]any)["listen_count"].(float64)
			}
		}
		return sum
	}

	t.Run("contract-empty", func(t *testing.T) {
		a := newProfileTestApp(t)
		base := "/apis/listenbrainz/1/stats/user/default/"
		for _, route := range []string{"daily-activity", "genre-activity"} {
			require.Equal(t, 200, a.request("OPTIONS", base+route, "", "", false).Code)
			w := a.request("GET", base+route, "", "", false)
			require.Equal(t, 204, w.Code, w.Body.String())
			require.Empty(t, w.Body.String())
			require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
			require.Contains(t, w.Header().Get("Vary"), "Authorization")
		}
		require.Equal(t, 404, a.request("GET", "/apis/listenbrainz/1/stats/user/missing/daily-activity", "", "", false).Code)
		w := a.request("GET", base+"daily-activity?range=decade", "", "", false)
		require.Equal(t, 400, w.Code)
		require.JSONEq(t, `{"code":400,"error":"Invalid range: decade"}`, w.Body.String())
	})

	t.Run("grid", func(t *testing.T) {
		a := newProfileTestApp(t)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Grid A", tsA.Unix()), "first-key", false).Code)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Grid B", tsB.Unix()), "first-key", false).Code)
		resolveFixtureHistory(t, a)
		w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/daily-activity", "", "", false)
		require.Equal(t, 200, w.Code, w.Body.String())

		// The weekday keys keep the upstream insertion order, not JSON's
		// alphabetical map sorting (Friday would otherwise precede Monday).
		body := w.Body.String()
		for _, pair := range [][2]string{{`"Monday"`, `"Friday"`}, {`"Tuesday"`, `"Wednesday"`}, {`"Saturday"`, `"Sunday"`}} {
			require.Less(t, strings.Index(body, pair[0]), strings.Index(body, pair[1]), pair)
		}

		var parsed struct {
			Payload struct {
				From        float64 `json:"from_ts"`
				To          float64 `json:"to_ts"`
				Range       string  `json:"range"`
				Source      string  `json:"source"`
				LastUpdated float64 `json:"last_updated"`
				User        string  `json:"user_id"`
			} `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &parsed))
		require.Equal(t, float64(1009843200), parsed.Payload.From) // 2002-01-01.
		require.LessOrEqual(t, parsed.Payload.To, float64(time.Now().Unix()))
		require.Equal(t, "all_time", parsed.Payload.Range)
		require.Equal(t, "sqlite", parsed.Payload.Source)
		require.LessOrEqual(t, parsed.Payload.LastUpdated, float64(time.Now().Unix()))
		require.Equal(t, "default", parsed.Payload.User)

		grid := days(t, body)
		require.Len(t, grid, 7)
		for _, name := range []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"} {
			cells, ok := grid[name].([]any)
			require.True(t, ok, name)
			require.Len(t, cells, 24, name)
			for hour, cell := range cells {
				require.Equal(t, float64(hour), cell.(map[string]any)["hour"], name)
			}
		}
		mondayCells := grid["Monday"].([]any)
		require.Equal(t, float64(1), mondayCells[0].(map[string]any)["listen_count"])
		require.Equal(t, float64(0), mondayCells[23].(map[string]any)["listen_count"])
		sundayCells := grid["Sunday"].([]any)
		require.Equal(t, float64(1), sundayCells[23].(map[string]any)["listen_count"])
		require.Equal(t, float64(0), sundayCells[0].(map[string]any)["listen_count"])
		require.Equal(t, float64(2), sumGrid(t, grid))

		// count/offset are ignored, even when invalid, like every activity route.
		for _, query := range []string{"count=bad&offset=-1", "count=0&offset=1"} {
			w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/daily-activity?"+query, "", "", false)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, float64(2), sumGrid(t, days(t, w.Body.String())))
		}
	})

	t.Run("week-window", func(t *testing.T) {
		a := newProfileTestApp(t)
		for _, pair := range [][2]any{{"In A", tsA.Unix()}, {"In B", tsB.Unix()}, {"Out C", tsC.Unix()}} {
			require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", pair[0].(string), pair[1].(int64)), "first-key", false).Code)
		}
		resolveFixtureHistory(t, a)
		w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/daily-activity?range=week", "", "", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		var parsed struct {
			Payload struct {
				From  float64 `json:"from_ts"`
				To    float64 `json:"to_ts"`
				Range string  `json:"range"`
			} `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &parsed))
		require.Equal(t, float64(monday.AddDate(0, 0, -7).Unix()), parsed.Payload.From)
		require.Equal(t, float64(monday.Unix()), parsed.Payload.To)
		require.Equal(t, "week", parsed.Payload.Range)
		grid := days(t, w.Body.String())
		// The week-before-last listen stays outside the ranking period.
		require.Equal(t, float64(2), sumGrid(t, grid))
		require.Equal(t, float64(1), grid["Sunday"].([]any)[23].(map[string]any)["listen_count"])
	})

	t.Run("privacy", func(t *testing.T) {
		a := newProfileTestApp(t)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Grid A", tsA.Unix()), "first-key", false).Code)
		resolveFixtureHistory(t, a)
		require.NoError(t, a.store.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
		path := "/apis/listenbrainz/1/stats/user/default/daily-activity"
		for _, key := range []string{"", "invalid", "second-key"} {
			require.Equal(t, 404, a.request("GET", path, "", key, false).Code)
		}
		require.Equal(t, 200, a.request("GET", path, "", "first-key", false).Code)
	})

	t.Run("undated", func(t *testing.T) {
		a := newProfileTestApp(t)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Grid A", tsA.Unix()), "first-key", false).Code)
		resolveFixtureHistory(t, a)
		require.NoError(t, a.store.Exec(`UPDATE listens SET listened_at=0`))
		require.Equal(t, 204, a.request("GET", "/apis/listenbrainz/1/stats/user/default/daily-activity", "", "first-key", false).Code)
	})
}

// TestListenBrainz350GenreActivity covers the upstream genre-activity
// envelope with the local enriched-catalog source: preference rules mirror the
// web genre chart (manual first, then occurrence, release, artist), values are
// lowercased and trimmed, only the top ten genres per hour survive with an
// alphabetical tiebreak, and no source field is emitted.
func TestListenBrainz350GenreActivity(t *testing.T) {
	genreAt := func(dayOffset int, hour int) int64 {
		return time.Date(2026, 12, 7+dayOffset, hour, 0, 0, 0, time.UTC).Unix()
	}
	rows := func(t *testing.T, a *profileTestApp, query string) (int, []map[string]any, map[string]any) {
		t.Helper()
		w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/genre-activity"+query, "", "", false)
		if w.Code == 204 {
			return w.Code, nil, nil
		}
		var body struct {
			Payload map[string]any `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		items, _ := body.Payload["genre_activity"].([]any)
		var out []map[string]any
		for _, item := range items {
			out = append(out, item.(map[string]any))
		}
		return w.Code, out, body.Payload
	}

	t.Run("preference-and-envelope", func(t *testing.T) {
		a := newProfileTestApp(t)
		seedGenreSources350(t, a)
		for _, sub := range []struct {
			track, release string
			ts             int64
		}{
			{"Song A", "Genre Album A", genreAt(0, 8)},
			{"Song B", "Genre Album B", genreAt(0, 9)},
			{"Song C", "Genre Album C", genreAt(0, 9) + 30*60},
		} {
			require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBodyRelease(sub.track, sub.release, sub.ts), "first-key", false).Code)
		}
		resolveFixtureHistory(t, a)

		// Listens exist but no genre was enriched yet: a bare 204.
		code, _, _ := rows(t, a, "")
		require.Equal(t, 204, code)

		ids := occurrenceIDs350(t, a, 1)
		require.Len(t, ids, 3)
		occA, occB, occC := ids[0], ids[1], ids[2]
		var releaseA, releaseB, artistC int64
		require.NoError(t, a.store.QueryRow(`SELECT release_id FROM occurrences WHERE id=?`, occA).Scan(&releaseA))
		require.NoError(t, a.store.QueryRow(`SELECT release_id FROM occurrences WHERE id=?`, occB).Scan(&releaseB))
		require.NoError(t, a.store.QueryRow(`SELECT artist_id FROM artist_tracks WHERE track_id=? LIMIT 1`, occC).Scan(&artistC))

		insertGenre350(t, a, 1, "occurrence", occA, "navidrome-subsonic", "Rock")
		insertGenre350(t, a, 1, "release", releaseA, "navidrome-subsonic", "Wrong")
		insertGenre350(t, a, 1, "release", releaseB, "navidrome-subsonic", "Jazz")
		insertGenre350(t, a, 1, "occurrence", occC, "musicbrainz", "rock")
		insertGenre350(t, a, 1, "occurrence", occC, "manual", "MPB")
		insertGenre350(t, a, 1, "artist", artistC, "navidrome-subsonic", "Metal")

		code, got, payload := rows(t, a, "")
		require.Equal(t, 200, code)
		// Values follow the web chart rule: lowercased and trimmed.
		require.Len(t, got, 3)
		require.Equal(t, []map[string]any{
			{"genre": "jazz", "hour": float64(9), "listen_count": float64(1)},
			{"genre": "mpb", "hour": float64(9), "listen_count": float64(1)},
			{"genre": "rock", "hour": float64(8), "listen_count": float64(1)},
		}, got)
		// The upstream genre route has no source field; do not add one.
		require.NotContains(t, payload, "source")
		require.Equal(t, float64(1009843200), payload["from_ts"])
		require.LessOrEqual(t, payload["to_ts"].(float64), float64(time.Now().Unix()))
		require.Equal(t, "all_time", payload["range"])
		require.LessOrEqual(t, payload["last_updated"].(float64), float64(time.Now().Unix()))
		require.Equal(t, "default", payload["user_id"])

		// count/offset are ignored, even when invalid.
		code, got, _ = rows(t, a, "?count=bad&offset=-1")
		require.Equal(t, 200, code)
		require.Len(t, got, 3)

		// The private-profile gate applies like every statistic.
		require.NoError(t, a.store.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id=1`))
		for _, key := range []string{"", "invalid", "second-key"} {
			require.Equal(t, 404, a.request("GET", "/apis/listenbrainz/1/stats/user/default/genre-activity", "", key, false).Code)
		}
		require.Equal(t, 200, a.request("GET", "/apis/listenbrainz/1/stats/user/default/genre-activity", "", "first-key", false).Code)

		// Undated legacy events never manufacture a genre cell.
		require.NoError(t, a.store.Exec(`UPDATE listens SET listened_at=0`))
		require.Equal(t, 204, a.request("GET", "/apis/listenbrainz/1/stats/user/default/genre-activity", "", "first-key", false).Code)
	})

	t.Run("top-ten-per-hour", func(t *testing.T) {
		a := newProfileTestApp(t)
		seedGenreSources350(t, a)
		for i := 1; i <= 12; i++ {
			track := fmt.Sprintf("Top T%02d", i)
			require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBodyRelease(track, "Top Album", genreAt(1, 10)+int64(i)*60), "first-key", false).Code)
		}
		resolveFixtureHistory(t, a)
		ids := occurrenceIDs350(t, a, 1)
		require.Len(t, ids, 12)
		for i, id := range ids {
			insertGenre350(t, a, 1, "occurrence", id, "navidrome-subsonic", fmt.Sprintf("G%02d", i+1))
		}
		code, got, _ := rows(t, a, "")
		require.Equal(t, 200, code)
		require.Len(t, got, 10)
		for i, row := range got {
			require.Equal(t, fmt.Sprintf("g%02d", i+1), row["genre"])
			require.Equal(t, float64(10), row["hour"])
			require.Equal(t, float64(1), row["listen_count"])
		}
	})

	t.Run("profile-isolation", func(t *testing.T) {
		a := newProfileTestApp(t)
		seedGenreSources350(t, a)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBodyRelease("Public Song", "Public Album", genreAt(0, 8)), "first-key", false).Code)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBodyRelease("Secret Song", "Secret Album", genreAt(0, 11)), "second-key", false).Code)
		resolveFixtureHistory(t, a)
		publicOcc := occurrenceIDs350(t, a, 1)[0]
		secretOcc := occurrenceIDs350(t, a, 2)[0]
		insertGenre350(t, a, 1, "occurrence", publicOcc, "navidrome-subsonic", "Public")
		insertGenre350(t, a, 2, "occurrence", secretOcc, "navidrome-subsonic", "Secret")

		w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/genre-activity", "", "", false)
		require.Equal(t, 200, w.Code)
		require.NotContains(t, w.Body.String(), "secret")
		require.Contains(t, w.Body.String(), "public")

		w = a.request("GET", "/apis/listenbrainz/1/stats/user/second/genre-activity", "", "", false)
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), "secret")
		require.NotContains(t, w.Body.String(), "public")

		require.Equal(t, 204, a.request("GET", "/apis/listenbrainz/1/stats/user/empty/genre-activity", "", "", false).Code)
	})
}

// TestListenBrainz350EvolutionBounds proves the artist-evolution series uses
// the generic stats selector periods (dates_for_stats_range), not the
// listening-activity comparison windows: week, month and year each exclude a
// listen just before their period start that the old bounds would have kept.
func TestListenBrainz350EvolutionBounds(t *testing.T) {
	now := time.Now().UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	check := func(t *testing.T, name, rangeValue string, from, to time.Time, unit string, inside, outside time.Time) {
		t.Helper()
		a := newProfileTestApp(t)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Inside", inside.Unix()), "first-key", false).Code)
		require.Equal(t, 200, a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", "Outside", outside.Unix()), "first-key", false).Code)
		resolveFixtureHistory(t, a)
		w := a.request("GET", "/apis/listenbrainz/1/stats/user/default/artist-evolution-activity?range="+rangeValue, "", "", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		var body struct {
			Payload struct {
				Rows  []map[string]any `json:"artist_evolution_activity"`
				From  float64          `json:"from_ts"`
				To    float64          `json:"to_ts"`
				Range string           `json:"range"`
			} `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, float64(from.Unix()), body.Payload.From, name)
		require.Equal(t, float64(to.Unix()), body.Payload.To, name)
		require.Equal(t, rangeValue, body.Payload.Range, name)
		require.Len(t, body.Payload.Rows, 1, name)
		require.Equal(t, unit, body.Payload.Rows[0]["time_unit"], name)
		require.EqualValues(t, 1, body.Payload.Rows[0]["listen_count"], name)
	}

	t.Run("week", func(t *testing.T) {
		monday := day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
		from := monday.AddDate(0, 0, -7)
		inside := from.Add(time.Hour)   // Monday 01:00 of the previous week.
		outside := from.Add(-time.Hour) // Sunday 23:00 of the week before last.
		check(t, "week", "week", from, monday, inside.UTC().Weekday().String(), inside, outside)
	})

	t.Run("month", func(t *testing.T) {
		monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		from := monthStart.AddDate(0, -1, 0)
		inside := from.Add(time.Hour)   // 01:00 on the first of the previous month.
		outside := from.Add(-time.Hour) // 23:00 on the last day of the month before.
		check(t, "month", "month", from, monthStart, strconv.Itoa(inside.UTC().Day()), inside, outside)
	})

	t.Run("year", func(t *testing.T) {
		yearStart := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
		from := yearStart.AddDate(-1, 0, 0)
		inside := from.Add(time.Hour)   // 01:00 on January 1 of the previous year.
		outside := from.Add(-time.Hour) // 23:00 on December 31 of the year before.
		check(t, "year", "year", from, yearStart, inside.UTC().Month().String(), inside, outside)
	})
}

// TestListenBrainz350Budget shares the existing read budget across the four
// snapshot routes added by the stats family.
func TestListenBrainz350Budget(t *testing.T) {
	a := newProfileTestApp(t)
	paths := []string{"/apis/listenbrainz/1/stats/user/default/releases", "/apis/listenbrainz/1/stats/user/default/listening-activity", "/apis/listenbrainz/1/stats/user/default/daily-activity", "/apis/listenbrainz/1/stats/user/default/genre-activity"}
	for i := range 32 {
		path := paths[i%len(paths)]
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
