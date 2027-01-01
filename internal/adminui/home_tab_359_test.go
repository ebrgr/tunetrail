package adminui_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestHomePageTab359 checks that only the owner sees and saves the Home page sections.
func TestHomePageTab359(t *testing.T) {
	ctx := context.Background()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	testfixtures.Profile(t, s, 1, "root", "Root", 1)
	testfixtures.Profile(t, s, 2, "ana", "Ana", 1)
	h, err := adminui.New(s, adminui.Options{ImageCache: imagecache.New(t.TempDir()), DisableRateLimit: true})
	require.NoError(t, err)
	login := func(id int32, role models.UserRole) *http.Cookie {
		t.Helper()
		require.NoError(t, s.Exec(fmt.Sprintf(`UPDATE users SET role='%s',password=x'01',status='active' WHERE id=%d`, role, id)))
		session, err := s.SaveSession(ctx, id, time.Now().Add(time.Hour), false)
		require.NoError(t, err)
		return &http.Cookie{Name: "tunetrail_session", Value: session.ID.String()}
	}
	root, owner := login(1, models.UserRoleAdmin), login(2, models.UserRoleUser)
	get := func(path string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	field := func(page, name string) string {
		t.Helper()
		match := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(page)
		require.Len(t, match, 2)
		return match[1]
	}
	// post fills the tokens of a fresh Home page tab of the signed-in user.
	post := func(target int32, cookie *http.Cookie, values url.Values) *httptest.ResponseRecorder {
		t.Helper()
		page := get("/account/home", cookie).Body.String()
		values.Set("csrf_token", field(page, "csrf_token"))
		values.Set("submission_token", field(page, "submission_token"))
		req := httptest.NewRequest("POST", fmt.Sprintf("/admin/profile/%d/home", target), strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	hidden := func(id int32) string {
		t.Helper()
		p, err := s.GetListeningProfileByID(ctx, id)
		require.NoError(t, err)
		return p.HomeHidden
	}
	form := func(shown ...string) url.Values {
		values := url.Values{"profile_slug": {"ana"}, "sections_present": {"1"}}
		for _, key := range shown {
			values.Set("show_"+key, "1")
		}
		return values
	}

	page := get("/account/home", owner)
	require.Equal(t, 200, page.Code)
	require.Contains(t, page.Body.String(), "Listening fingerprint")
	require.Contains(t, page.Body.String(), `name="show_milestones"`)
	require.NotContains(t, page.Body.String(), "Your listening style")
	require.NotContains(t, page.Body.String(), `name="show_daily_activity"`)
	require.NotContains(t, page.Body.String(), `name="show_weekday_activity"`)
	require.Equal(t, len(models.HomeSections), strings.Count(page.Body.String(), `name="show_`))
	require.Equal(t, len(models.HomeSections), strings.Count(page.Body.String(), ` checked>`), "everything is shown by default")

	saved := post(2, owner, form(models.HomeQuickFacts, models.HomeHours))
	require.Equal(t, 303, saved.Code, saved.Body.String())
	require.Equal(t, "/account/home", saved.Header().Get("Location"))
	require.Equal(t, "period_comparison,period_facts,fingerprint,metadata,software,rediscovery,milestones", hidden(2))
	require.Equal(t, 2, strings.Count(get("/account/home", owner).Body.String(), ` checked>`))

	// Neither an invalid selection nor a form without the marker changes what is stored.
	twice, odd := form(models.HomeHours), form()
	twice.Add("show_"+models.HomeHours, "1")
	odd.Set("show_"+models.HomeHours, "on")
	for _, bad := range []url.Values{form("activity"), twice, odd, {"profile_slug": {"ana"}}} {
		require.Equal(t, 400, post(2, owner, bad).Code)
	}
	// The administrator role does not edit the Home of another account.
	require.Equal(t, 403, post(2, root, form(models.HomeQuickFacts)).Code)
	require.NotContains(t, get("/admin?profile=2", root).Body.String(), "/account/home")
	require.Equal(t, "period_comparison,period_facts,fingerprint,metadata,software,rediscovery,milestones", hidden(2))
	require.Empty(t, hidden(1))

	// Unchecking every box is a valid choice.
	require.Equal(t, 303, post(2, owner, form()).Code)
	require.Equal(t, strings.Join(models.HomeSections, ","), hidden(2))

	// A request without the CSRF token is refused.
	req := httptest.NewRequest("POST", "/admin/profile/2/home", strings.NewReader(form(models.HomeHours).Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(owner)
	refused := httptest.NewRecorder()
	h.ServeHTTP(refused, req)
	require.Equal(t, 403, refused.Code)
}
