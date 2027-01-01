package engine

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/stretchr/testify/require"
)

// TestStandaloneMergeAdmin244 exercises the search, reviewed forms and legacy undo contract over HTTP.
func TestStandaloneMergeAdmin244(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, identified := range []bool{false, true} {
			t.Run(fmt.Sprintf("reverse=%t/identified=%t", reverse, identified), func(t *testing.T) {
				a := newProfileTestApp(t)
				for _, q := range []string{
					`INSERT INTO artists(id) VALUES(50)`,
					`INSERT INTO artist_aliases VALUES(50,'Shared Artist','User',1)`,
					`INSERT INTO releases(id,various_artists) VALUES(50,0)`,
					`INSERT INTO release_aliases VALUES(50,'Album','User',1)`,
					`INSERT INTO tracks(id,release_id,duration) VALUES(60,50,180)`,
					`INSERT INTO track_aliases VALUES(60,'Song','User',1)`,
					`INSERT INTO artist_tracks VALUES(50,60,1)`,
					`INSERT INTO recordings(id) VALUES(90)`,
					// A lower ID forces the ranking to render the standalone occurrence's credits.
					`INSERT INTO occurrences(id,recording_id,presented_title) VALUES(10,90,'Song')`,
					`INSERT INTO occurrence_credits VALUES(10,0,'Shared Artist',50)`,
					`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(2,60,100),(2,10,101),(3,10,102)`,
					`UPDATE users SET status='active',role='user',password=X'01' WHERE id=2`,
				} {
					require.NoError(t, a.store.Exec(q))
				}
				if identified {
					require.NoError(t, a.store.Exec(`UPDATE recordings SET musicbrainz_id='fa000000-0000-4000-8000-000000000001'
                        WHERE id=(SELECT recording_id FROM occurrences WHERE id=60)`))
					require.NoError(t, a.store.Exec(`UPDATE recordings SET musicbrainz_id='fa000000-0000-4000-8000-000000000002' WHERE id=90`))
				}
				member, err := a.store.SaveSession(t.Context(), 2, time.Now().Add(time.Hour), false)
				require.NoError(t, err)
				languages, err := i18n.Load("../langs")
				require.NoError(t, err)
				h, err := adminui.New(a.store, adminui.Options{ImageCache: TestImageCache(), Imports: TestImports(), TempDir: t.TempDir(), Languages: languages, DisableRateLimit: true})
				require.NoError(t, err)
				call := func(method, path string, values url.Values, cookie string) *httptest.ResponseRecorder {
					r := httptest.NewRequest(method, path, strings.NewReader(values.Encode()))
					if values != nil {
						r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					}
					r.Header.Set("Accept-Language", "pt-BR")
					r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: cookie})
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					return w
				}
				field := func(w *httptest.ResponseRecorder, name string) string {
					t.Helper()
					m := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
					require.Len(t, m, 2, w.Body.String())
					return m[1]
				}
				from, to := 60, 10
				if reverse {
					from, to = to, from
				}
				base := fmt.Sprintf("/second/manage/track/%d", from)
				search := call("GET", base+"/merge?merge_query=Song", nil, a.cookie)
				require.Equal(t, 200, search.Code, search.Body.String())
				if !reverse {
					require.Contains(t, search.Body.String(), "Lançamento desconhecido")
				}
				links := regexp.MustCompile(`href="([^"]+/review\?action=merge[^"]+)"`).FindAllStringSubmatch(search.Body.String(), -1)
				require.Len(t, links, 1, search.Body.String())
				link := html.UnescapeString(links[0][1])
				require.Contains(t, link, fmt.Sprintf("to=%d", to))
				if identified {
					clear := "destination"
					if reverse {
						clear = "1"
					}
					require.Contains(t, link, "clear_mbid="+clear)
					require.Contains(t, search.Body.String(), "Revisar a limpeza")
				}
				require.Equal(t, 403, call("GET", link, nil, member.ID.String()).Code)
				review := call("GET", link, nil, a.cookie)
				require.Equal(t, 200, review.Code, review.Body.String())
				if identified {
					require.Contains(t, review.Body.String(), "MusicBrainz")
				}
				confirm := url.Values{"csrf_token": {field(review, "csrf_token")}, "plan": {field(review, "plan")},
					"confirm": {"1"}, "profile_id": {"2"}, "profile_slug": {"second"}}
				bad, err := url.ParseQuery(confirm.Encode())
				require.NoError(t, err)
				bad.Set("csrf_token", "bad")
				require.Equal(t, 403, call("POST", base+"/confirm", bad, a.cookie).Code)
				require.Equal(t, 403, call("POST", base+"/confirm", confirm, member.ID.String()).Code)
				bad, err = url.ParseQuery(confirm.Encode())
				require.NoError(t, err)
				bad.Set("profile_id", "3")
				bad.Set("profile_slug", "empty")
				require.Equal(t, 400, call("POST", base+"/confirm", bad, a.cookie).Code)
				// The plan cannot be consumed from a different profile's route.
				wrongRoute := fmt.Sprintf("/empty/manage/track/%d/confirm", from)
				require.Equal(t, 409, call("POST", wrongRoute, bad, a.cookie).Code)
				done := call("POST", base+"/confirm", confirm, a.cookie)
				require.Equal(t, 303, done.Code, done.Body.String())
				var joined bool
				require.NoError(t, a.store.QueryRow(`SELECT (SELECT recording_id FROM occurrences WHERE id=10)=(SELECT recording_id FROM occurrences WHERE id=60)`).Scan(&joined))
				require.True(t, joined)
				for profile, count := range map[int32]int64{2: 2, 3: 1} {
					n, err := a.store.ProfileListenCount(t.Context(), profile)
					require.NoError(t, err)
					require.Equal(t, count, n)
					rank, err := a.store.GetTopTracksPaginated(db.WithProfile(t.Context(), profile), db.GetItemsOpts{Page: 1, Limit: 10, Timeframe: db.Timeframe{Period: db.PeriodAllTime}})
					require.NoError(t, err)
					require.Len(t, rank.Items, 1)
					require.Equal(t, "Shared Artist", rank.Items[0].Item.Artists[0].Name)
				}
				require.Equal(t, 409, call("POST", base+"/confirm", confirm, a.cookie).Code)
				undo := undoForm332(t, a, "second", int(from), int(to))
				require.Equal(t, 303, undo.Code, undo.Body.String())
				require.NoError(t, a.store.QueryRow(`SELECT (SELECT recording_id FROM occurrences WHERE id=10)=(SELECT recording_id FROM occurrences WHERE id=60)`).Scan(&joined))
				require.False(t, joined)
			})
		}
	}
}
