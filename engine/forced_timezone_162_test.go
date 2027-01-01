package engine

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// browserZone162 is the zone every request of these tests claims, different from both forced zones.
const browserZone162 = "Asia/Tokyo"

// zoneServer162 is one server of the test. The music of zoneApp162 makes June 2023 hold a different
// number of listens in each zone, so a caller that misses the forced zone changes a count.
type zoneServer162 struct {
	*profileTestApp
	zone string // the zone that must be in effect
	june int    // listens of June 2023 in that zone
}

func zoneApp162(t *testing.T, forced string) *profileTestApp {
	t.Helper()
	var loc *time.Location
	if forced != "" {
		var err error
		loc, err = time.LoadLocation(forced)
		require.NoError(t, err)
	}
	a := newProfileTestAppOver(t, &mbz.MbzErrorCaller{}, TestImageCache(), TestImports(), loc)
	for _, statement := range []string{
		`INSERT INTO artists(id) VALUES(10)`,
		`INSERT INTO artist_aliases VALUES(10,'Artist','User',1)`,
		`INSERT INTO releases(id,various_artists) VALUES(11,0)`,
		`INSERT INTO release_aliases VALUES(11,'Album','User',1)`,
		`INSERT INTO artist_releases VALUES(10,11,1)`,
		`INSERT INTO tracks(id,release_id,duration) VALUES(12,11,60)`,
		`INSERT INTO track_aliases VALUES(12,'Song','User',1)`,
		`INSERT INTO artist_tracks VALUES(10,12,1)`,
	} {
		require.NoError(t, a.store.Exec(statement))
	}
	for i, at := range []string{
		"2023-05-31T11:00:00Z", // already June in Kiritimati (+14) only
		"2023-06-11T12:00:00Z", "2023-06-12T12:00:00Z", "2023-06-13T12:00:00Z", "2023-06-14T12:00:00Z", "2023-06-15T12:00:00Z",
		"2023-06-30T16:00:00Z", "2023-06-30T17:00:00Z", // still June in Pago Pago (-11) only
	} {
		when, err := time.Parse(time.RFC3339, at)
		require.NoError(t, err)
		require.NoError(t, a.store.Exec(fmt.Sprintf(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(2,12,%d,'event-%d')`, when.Unix(), i)))
	}
	return a
}

// zoneServers162 starts two servers with different forced zones and one without, in one process.
func zoneServers162(t *testing.T) []zoneServer162 {
	t.Helper()
	return []zoneServer162{
		{zoneApp162(t, "Pacific/Kiritimati"), "Pacific/Kiritimati", 6},
		{zoneApp162(t, "Pacific/Pago_Pago"), "Pacific/Pago_Pago", 7},
		{zoneApp162(t, ""), browserZone162, 5},
	}
}

// request162 signs in with the session of the server. A zone in headers["tz"] travels in the same
// Cookie header, as a browser sends it.
func request162(s *profileTestApp, method, path string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
	all := map[string]string{"Cookie": "tunetrail_session=" + s.cookie}
	for name, value := range headers {
		if name == "tz" {
			all["Cookie"] += "; tz=" + value
			continue
		}
		all[name] = value
	}
	return taskRequest139(s, method, path, "", form, all)
}

// eachBrowser162 repeats a request with the zone of the browser in the cookie and in the address.
func eachBrowser162(t *testing.T, run func(t *testing.T, address func(string) string, headers map[string]string)) {
	t.Run("cookie", func(t *testing.T) {
		run(t, func(path string) string { return path }, map[string]string{"tz": browserZone162})
	})
	t.Run("query", func(t *testing.T) {
		run(t, func(path string) string {
			separator := "?"
			if strings.Contains(path, "?") {
				separator = "&"
			}
			return path + separator + "tz=" + url.QueryEscape(browserZone162)
		}, map[string]string{})
	})
}

// TestForcedTimezoneOnEveryRoute162 sends the same requests to three servers that run side by side.
// The forced zone must win on the JSON routes, the pages and the card image; the
// server without a forced zone must keep following the browser.
func TestForcedTimezoneOnEveryRoute162(t *testing.T) {
	servers := zoneServers162(t)
	eachBrowser162(t, func(t *testing.T, address func(string) string, headers map[string]string) {
		cards := map[string]string{}
		for _, s := range servers {
			get := func(path, key string) string {
				t.Helper()
				all := map[string]string{}
				maps.Copy(all, headers)
				if key != "" {
					all["Authorization"] = "Token " + key
				}
				w := request162(s.profileTestApp, http.MethodGet, address(path), nil, all)
				require.Equal(t, 200, w.Code, "%s %s: %s", s.zone, path, w.Body.String())
				return w.Body.String()
			}

			// JSON routes: the profile statistics, the dashboard statistics and the history.
			june := "?year=2023&month=6"
			for path, key := range map[string]string{
				"/apis/tunetrail/v1/profiles/second/stats" + june: "",
				"/apis/tunetrail/v1/stats" + june:                 "second-key",
			} {
				var stats struct {
					Count int `json:"listen_count"`
				}
				require.NoError(t, json.Unmarshal([]byte(get(path, key)), &stats))
				require.Equal(t, s.june, stats.Count, "%s %s", s.zone, path)
			}
			var history struct {
				Total int `json:"total_record_count"`
			}
			body := get("/apis/tunetrail/v1/listens"+june, "second-key")
			require.NoError(t, json.Unmarshal([]byte(body), &history))
			require.Equal(t, s.june, history.Total, s.zone)
			require.Contains(t, body, `"timezone":"`+s.zone+`"`)

			// Every page that shows dates or totals. The header is what an open page compares to reload.
			for _, path := range []string{
				"/second", "/second?period=all_time", "/second/listens" + june, "/second/milestones", "/second/obsessions",
				"/second/chart/top/artists" + june, "/second/chart/top/albums" + june, "/second/chart/top/tracks" + june,
				"/second/chart/top/genres" + june, "/second/chart/top/decades" + june, "/second/chart/top/countries" + june,
				"/second/artist/10", "/second/album/11", "/second/track/12",
				"/second/rewind" + june, "/second/rewind/share" + june,
			} {
				w := request162(s.profileTestApp, http.MethodGet, address(path), nil, headers)
				require.Equal(t, 200, w.Code, "%s %s: %s", s.zone, path, w.Body.String())
				require.Contains(t, w.Body.String(), `data-timezone="`+s.zone+`"`, "%s %s", s.zone, path)
				require.Equal(t, s.zone, w.Header().Get("X-TuneTrail-Timezone"), "%s %s", s.zone, path)
			}
			require.Equal(t, s.june, strings.Count(get("/second/listens"+june, ""), `data-track-id="12"`), s.zone)
			forced := fmt.Sprintf(`data-force-timezone="%t"`, s.zone != browserZone162)
			require.Contains(t, get("/second", ""), forced, s.zone)

			// The image of a card draws the count of the month, which differs in each zone.
			card := get("/second/rewind/card.png?card=month&year=2023&month=6", "")
			cards[fmt.Sprintf("%x", sha256.Sum256([]byte(card)))] = s.zone
		}
		require.Len(t, cards, 3, "two zones produced the same card")
	})
}

// TestForcedTimezoneInManagement162 covers the editor pages, their fragments and the two actions that read a zone: a
// new listen without a zone, and the history page that remains after a listen is deleted.
func TestForcedTimezoneInManagement162(t *testing.T) {
	eachBrowser162(t, func(t *testing.T, address func(string) string, headers map[string]string) {
		for _, s := range zoneServers162(t) {
			base := "/second/manage/track/12"
			open := func(path string) url.Values {
				t.Helper()
				w := request162(s.profileTestApp, http.MethodGet, address(path), nil, headers)
				require.Equal(t, 200, w.Code, w.Body.String())
				form := url.Values{"profile_id": {"2"}, "profile_slug": {"second"}}
				form.Set("csrf_token", taskField139(t, w, "csrf_token"))
				form.Set("submission_token", taskField139(t, w, "submission_token"))
				if strings.Contains(path, "/add-listen") {
					require.Contains(t, w.Body.String(), `placeholder="`+s.zone+`"`)
				}
				return form
			}

			// The dialogs over the public pages ask for the same tasks as fragments.
			loc, err := time.LoadLocation(s.zone)
			require.NoError(t, err)
			fragment := map[string]string{"X-TuneTrail-Partial": "1", "X-TuneTrail-Dialog": "1"}
			maps.Copy(fragment, headers)
			last := time.Date(2023, 6, 30, 17, 0, 0, 0, time.UTC)
			local := `datetime="` + last.In(loc).Format(time.RFC3339) + `"`
			w := request162(s.profileTestApp, http.MethodGet, address(base+"/listens"), nil, headers)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Contains(t, html.UnescapeString(w.Body.String()), local, s.zone)
			for path, want := range map[string]string{
				fmt.Sprintf("/listen?listen_at=%d&event_id=event-7&partial=1", last.Unix()): local,
				"/add-listen?partial=1": `placeholder="` + s.zone + `"`,
			} {
				w := request162(s.profileTestApp, http.MethodGet, address(base+path), nil, fragment)
				require.Equal(t, 200, w.Code, w.Body.String())
				require.NotContains(t, w.Body.String(), "<html")
				require.Contains(t, html.UnescapeString(w.Body.String()), want, "%s %s", s.zone, path)
			}

			form := open(base + "/add-listen")
			form.Set("return_to", address(base+"/add-listen"))
			form.Set("local_time", "2022-02-03T12:34")
			form.Set("timezone", "")
			form.Set("offset", "")
			w = request162(s.profileTestApp, http.MethodPost, base+"/listen-add", form, headers)
			require.Equal(t, 303, w.Code, w.Body.String())
			var count int
			require.NoError(t, s.store.QueryRow(`SELECT count(*) FROM listens WHERE profile_id=2 AND listened_at=?`,
				time.Date(2022, 2, 3, 12, 34, 0, 0, loc).Unix()).Scan(&count))
			require.Equal(t, 1, count, s.zone)

			// One listen per page: the return address asks for a page past the end of every zone.
			deleted, err := time.Parse(time.RFC3339, "2023-06-11T12:00:00Z")
			require.NoError(t, err)
			form = open(fmt.Sprintf("%s/listen?listen_at=%d&event_id=event-1", base, deleted.Unix()))
			form.Set("return_to", address("/second/listens?year=2023&month=6&limit=1&page=50"))
			form.Set("unix", fmt.Sprint(deleted.Unix()))
			form.Set("event_id", "event-1")
			form.Set("confirm", "1")
			w = request162(s.profileTestApp, http.MethodPost, base+"/listen-delete", form, headers)
			require.Equal(t, 303, w.Code, w.Body.String())
			back, err := url.Parse(w.Header().Get("Location"))
			require.NoError(t, err)
			require.Equal(t, fmt.Sprint(s.june-1), back.Query().Get("page"), s.zone)
		}
	})
}

// TestForcedTimezoneReturnAddress162 checks the address to return to, which is refused when its
// period does not exist yet. The answer differs between the zones only around midnight, so the
// clock is simulated.
func TestForcedTimezoneReturnAddress162(t *testing.T) {
	const kiritimati, pagoPago = "Pacific/Kiritimati", "Pacific/Pago_Pago"
	for _, tc := range []struct {
		name, address string
		now           time.Time
		accepted      map[string]bool // by forced zone; empty is the zone of the browser
	}{
		// The month has started in Kiritimati and in Tokyo, and not yet in Pago Pago.
		{"rewind", "/second/rewind?year=2000&month=1", time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
			map[string]bool{kiritimati: true, pagoPago: false, "": true}},
		// A week without a year is the latest one: 2005 has just ended in Kiritimati and in Tokyo and
		// had no week 53, while Pago Pago is still in 2005 and finds the week 53 of 2004.
		{"history", "/second/listens?week=53", time.Date(2006, 1, 2, 0, 0, 0, 0, time.UTC),
			map[string]bool{kiritimati: false, pagoPago: true, "": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(time.Until(tc.now)) // the simulated clock starts in 2000
				for zone, accepted := range tc.accepted {
					a := zoneApp162(t, zone)
					w := request162(a, http.MethodGet, "/admin/sign-out?return="+url.QueryEscape(tc.address), nil, map[string]string{"tz": browserZone162})
					require.Equal(t, 200, w.Code, w.Body.String())
					next := `href="` + html.EscapeString(tc.address) + `"`
					require.Equal(t, accepted, strings.Contains(w.Body.String(), next), "forced zone %q", zone)
				}
			})
		})
	}
}
