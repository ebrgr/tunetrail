package engine

import (
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// profileForm332 submits the actual identity form with a fresh session-bound ticket.
func profileForm332(t *testing.T, a *profileTestApp, cookie string, id int32, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	p, err := a.store.GetListeningProfileByID(t.Context(), id)
	require.NoError(t, err)
	page := taskRequest139(a, "GET", "/account", cookie, nil, nil)
	form := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "submission_token": {taskField139(t, page, "submission_token")}, "profile_slug": {p.Slug}, "display_name": {p.DisplayName}, "slug": {p.Slug}}
	maps.Copy(form, values)
	return taskRequest139(a, "POST", fmt.Sprintf("/admin/profile/%d/save", id), cookie, form, nil)
}

// mediaForm332 preserves the browser's explicit profile and task context.
func mediaForm332(t *testing.T, a *profileTestApp, cookie, slug, kind string, id int, action string, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	p, err := a.store.GetListeningProfile(t.Context(), slug)
	require.NoError(t, err)
	base := fmt.Sprintf("/%s/manage/%s/%d", slug, kind, id)
	task := "edit"
	if action == "listen-add" || action == "listen-delete" {
		task = "add-listen"
	}
	if action == "listen-delete" {
		task = "listen?listen_at=" + url.QueryEscape(values.Get("unix"))
		if values.Get("event_id") != "" {
			task += "&event_id=" + url.QueryEscape(values.Get("event_id"))
		}
	}
	page := taskRequest139(a, "GET", base+"/"+task, cookie, nil, nil)
	require.Equal(t, 200, page.Code, page.Body.String())
	form := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "submission_token": {taskField139(t, page, "submission_token")}, "profile_slug": {slug}, "profile_id": {fmt.Sprint(p.ID)}}
	maps.Copy(form, values)
	return taskRequest139(a, "POST", base+"/"+action, cookie, form, nil)
}

// mergeForm332 reviews and confirms a catalog merge through the production router.
func mergeForm332(t *testing.T, a *profileTestApp, slug, kind string, from, to int) {
	t.Helper()
	p, err := a.store.GetListeningProfile(t.Context(), slug)
	require.NoError(t, err)
	base := fmt.Sprintf("/%s/manage/%s/%d", slug, kind, from)
	review := taskRequest139(a, "GET", fmt.Sprintf("%s/review?action=merge&to=%d", base, to), a.cookie, nil, nil)
	require.Equal(t, 200, review.Code, review.Body.String())
	form := url.Values{"csrf_token": {taskField139(t, review, "csrf_token")}, "plan": {taskField139(t, review, "plan")}, "confirm": {"1"}, "profile_id": {fmt.Sprint(p.ID)}, "profile_slug": {slug}}
	out := taskRequest139(a, "POST", base+"/confirm", a.cookie, form, nil)
	require.Equal(t, 303, out.Code, out.Body.String())
}

// undoForm332 chooses the listed undo by source and destination, including its protected fields.
func undoForm332(t *testing.T, a *profileTestApp, slug string, from, to int) *httptest.ResponseRecorder {
	t.Helper()
	page := taskRequest139(a, "GET", fmt.Sprintf("/%s/manage/track/%d/merge", slug, to), a.cookie, nil, nil)
	require.Equal(t, 200, page.Code, page.Body.String())
	for _, m := range regexp.MustCompile(`(?s)<form method="post" action="([^"]+/merge-undo)">(.*?)</form>`).FindAllStringSubmatch(page.Body.String(), -1) {
		fields := url.Values{}
		for _, v := range regexp.MustCompile(`type="hidden" name="([^"]+)" value="([^"]*)"`).FindAllStringSubmatch(m[2], -1) {
			fields.Set(v[1], html.UnescapeString(v[2]))
		}
		if fields.Get("source") == strconv.Itoa(from) && fields.Get("destination") == strconv.Itoa(to) {
			return taskRequest139(a, "POST", m[1], a.cookie, fields, nil)
		}
	}
	t.Fatal("missing undo form")
	return nil
}

// removeListen332 retains exact-event selection and confirmation in the HTML action.
func removeListen332(t *testing.T, a *profileTestApp, cookie, slug string, id int, stamp int64, event string) *httptest.ResponseRecorder {
	t.Helper()
	fields := url.Values{"unix": {fmt.Sprint(stamp)}, "confirm": {"1"}}
	if event != "" {
		fields.Set("event_id", event)
	}
	return mediaForm332(t, a, cookie, slug, "track", id, "listen-delete", fields)
}

// manualListen332 submits minute-aligned UTC fixtures through the existing local-time form.
func manualListen332(t *testing.T, a *profileTestApp, slug string, id int, stamp int64) *httptest.ResponseRecorder {
	t.Helper()
	return mediaForm332(t, a, a.cookie, slug, "track", id, "listen-add", url.Values{"local_time": {time.Unix(stamp, 0).UTC().Format("2006-01-02T15:04")}, "timezone": {"UTC"}})
}

// sessionCookie332 selects the session among the preauth cookie clearing headers.
func sessionCookie332(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == "tunetrail_session" {
			return c
		}
	}
	t.Fatal("session cookie missing")
	return nil
}
