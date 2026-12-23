package webui

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

var profileDialog = regexp.MustCompile(`(?s)<dialog id="profiles-dialog".*?</dialog>`)
var profileOption = regexp.MustCompile(`<a\s+href="([^"]*)"`)

// TestShareProfileSwitch64 follows every link of the profile switcher on the share page. Beta
// has too few plays for a card, empty has none, and the two locked profiles require sign-in:
// "mine" belongs to the signed-in user and "locked" to somebody else.
func TestShareProfileSwitch64(t *testing.T) {
	s := shareStore(t)
	// Each fixture profile belongs to the user with the same id.
	testfixtures.Profile(t, s, 4, "mine", "Mine", 1)
	testfixtures.Profile(t, s, 5, "locked", "Locked", 1)
	require.NoError(t, s.Exec(`UPDATE users SET password=x'01',status='active',role=CASE id WHEN 1 THEN 'admin' ELSE 'user' END WHERE id IN (1,4)`))
	require.NoError(t, s.Exec(`UPDATE listening_profiles SET require_login=1 WHERE id IN (4,5)`))
	h, err := NewHandler(s, Options{Sessions: s, Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }})
	require.NoError(t, err)

	for _, viewer := range []struct {
		name     string
		userID   int32
		profiles []string
	}{
		{"visitor", 0, []string{"alpha", "beta", "empty"}},
		{"signed in", 4, []string{"alpha", "beta", "empty", "mine"}},
		{"administrator", 1, []string{"alpha", "beta", "empty", "mine", "locked"}},
	} {
		cookie := ""
		if viewer.userID != 0 {
			session, err := s.SaveSession(t.Context(), viewer.userID, time.Now().Add(time.Hour), false)
			require.NoError(t, err)
			cookie = session.ID.String()
		}
		request := func(path string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("GET", path, nil)
			if cookie != "" {
				r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: cookie})
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		// An empty value leaves the parameter out.
		queries := []url.Values{{"year": {"2026"}, "month": {"5"}, "tz": {"UTC"}, "show_time": {"1"}, "theme": {"pearl"}, "name": {"1"}, "format": {"stories"}, "set": {"recut"}}}
		for _, format := range []string{"", "feed", "stories"} {
			for _, set := range []string{"", "recut"} {
				for _, year := range []string{"", "2025", "2026"} {
					for _, month := range []string{"", "5"} {
						q := url.Values{}
						for key, value := range map[string]string{"format": format, "set": set, "year": year, "month": month} {
							if value != "" {
								q.Set(key, value)
							}
						}
						queries = append(queries, q)
					}
				}
			}
		}
		for _, q := range queries {
			path := queryURL("/alpha/rewind/share", q)
			t.Run(viewer.name+" "+path, func(t *testing.T) {
				w := request(path)
				require.Equal(t, 200, w.Code)
				got, want := []string{}, []string{}
				for _, m := range profileOption.FindAllStringSubmatch(profileDialog.FindString(w.Body.String()), -1) {
					// The dialog ends with the link to the directory.
					if link := html.UnescapeString(m[1]); link != "/" {
						got = append(got, link)
						require.Equal(t, 200, request(link).Code, link)
					}
				}
				for _, slug := range viewer.profiles {
					want = append(want, queryURL("/"+slug+"/rewind/share", q))
				}
				require.ElementsMatch(t, want, got)
			})
		}
		// Every other page keeps listing all profiles.
		dialog := profileDialog.FindString(request("/alpha/rewind?year=2026").Body.String())
		require.Contains(t, dialog, `href="/locked/rewind?year=2026"`)
	}
	// Rewind still refuses what only the share page understands.
	require.Equal(t, 400, pageRequest(h, "/beta/rewind?format=stories&year=2026").Code)
}
