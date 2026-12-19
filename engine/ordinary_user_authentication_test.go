package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestOrdinaryLoginKeepsAdminRoutesClosed exercises the production HTML and JSON boundaries.
func TestOrdinaryLoginKeepsAdminRoutesClosed(t *testing.T) {
	a := newProfileTestApp(t)
	_, err := a.store.SaveUser(context.Background(), db.SaveUserOpts{Username: "listener", Password: "test-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	login := signIn128(t, a, "listener", "test-password", "")
	require.Equal(t, 303, login.Code)
	cookie := sessionCookie332(t, login)
	for _, path := range []string{"/admin", "/admin/settings", "/admin/profile/1/delete-review", "/admin/profile/1/export"} {
		r := httptest.NewRequest("GET", "http://koito.test"+path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		require.Equal(t, 403, w.Code, path)
	}
	r := httptest.NewRequest("POST", "http://koito.test/admin/profile/1/save", strings.NewReader(""))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, 403, w.Code)
	// Both roles sign out with the session-bound administration form.
	page := taskRequest139(a, "GET", "/admin/sign-out", cookie.Value, nil, nil)
	form := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "submission_token": {taskField139(t, page, "submission_token")}}
	require.Equal(t, 303, taskRequest139(a, "POST", "/admin/logout", cookie.Value, form, nil).Code)
	_, err = admin.Login(context.Background(), a.store, "listener", "wrong-password", false)
	require.ErrorIs(t, err, admin.ErrUnauthorized)
}

// TestMalformedLoginAttemptsShareGlobalBudget proves HTML preserves the original ten-attempt budget.
func TestMalformedLoginAttemptsShareGlobalBudget(t *testing.T) {
	a := newProfileTestApp(t)
	for i := 0; i < 10; i++ {
		path := "/admin/login"
		// Invalid bodies count before authentication, across accounts and client addresses.
		r := httptest.NewRequest("POST", "http://koito.test"+path, strings.NewReader(`{}`))
		r.RemoteAddr = "192.0.2.1:1234"
		w := httptest.NewRecorder()
		a.router.ServeHTTP(w, r)
		require.NotEqual(t, http.StatusTooManyRequests, w.Code)
	}
	r := httptest.NewRequest("POST", "http://koito.test/admin/login", strings.NewReader(`{"username":"another-account"}`))
	r.RemoteAddr = "198.51.100.2:9876"
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	require.Equal(t, http.StatusTooManyRequests, w.Code)

}

// TestOrdinaryHTMLLoginAndSessionScopedLogout prevents a non-admin cookie from trapping a browser at a forbidden page.
func TestOrdinaryHTMLLoginAndSessionScopedLogout(t *testing.T) {
	a := taskApp139(t)
	user, err := a.store.SaveUser(context.Background(), db.SaveUserOpts{Username: "listener", Password: "test-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	loginPage := taskRequest139(a, "GET", "/admin", "", nil, nil)
	form := url.Values{"csrf_token": {taskField139(t, loginPage, "csrf_token")}, "username": {"listener"}, "password": {"test-password"}}
	r := httptest.NewRequest("POST", "http://koito.test/admin/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range loginPage.Result().Cookies() {
		r.AddCookie(cookie)
	}
	logged := httptest.NewRecorder()
	a.router.ServeHTTP(logged, r)
	require.Equal(t, 303, logged.Code)
	require.Equal(t, "/account", logged.Header().Get("Location"))
	var userCookie string
	for _, cookie := range logged.Result().Cookies() {
		if cookie.Name == "tunetrail_session" {
			userCookie = cookie.Value
		}
	}
	require.NotEmpty(t, userCookie)
	profiles, err := a.store.ListListeningProfiles(context.Background())
	require.NoError(t, err)
	var ownLink string
	for _, profile := range profiles {
		if profile.UserID == user.ID {
			ownLink = fmt.Sprintf(`href="/admin?profile=%d"`, profile.ID)
		}
	}
	require.NotEmpty(t, ownLink)
	profileLinks := regexp.MustCompile(`href="/admin\?profile=[0-9]+"`)
	for _, tc := range []struct{ locale, message, button string }{
		{"en", "Your account does not have permission to access this page.", "Sign out"},
		{"pt-BR", "Sua conta não tem permissão para acessar esta página.", "Sair"},
	} {
		page := taskRequest139(a, "GET", "/admin", userCookie, nil, map[string]string{"Cookie": "tunetrail_session=" + userCookie + "; tunetrail_language=" + tc.locale})
		require.Equal(t, 403, page.Code)
		require.Contains(t, page.Body.String(), tc.message)
		require.Contains(t, page.Body.String(), tc.button)
		require.Contains(t, page.Body.String(), `href="/admin/sign-out?return=%2Fadmin"`)
		// ISSUE-126: there is no separate profile entry; the denied page never links to a profile.
		require.Empty(t, profileLinks.FindAllString(page.Body.String(), -1))
		require.NotContains(t, page.Body.String(), ownLink)
		for _, secret := range []string{`href="/admin/settings"`, `action="/admin/profile/create"`, `action="/admin/account/password"`, "Source Track"} {
			require.NotContains(t, page.Body.String(), secret)
		}
	}
	page := taskRequest139(a, "GET", "/admin/sign-out", userCookie, nil, nil)
	logout := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "submission_token": {taskField139(t, page, "submission_token")}}
	require.Equal(t, 403, taskRequest139(a, "POST", "/admin/logout", userCookie, url.Values{}, nil).Code)
	other := taskRequest139(a, "GET", "/admin/sign-out", a.cookie, nil, nil)
	wrong := url.Values{"csrf_token": {taskField139(t, other, "csrf_token")}, "submission_token": {logout.Get("submission_token")}}
	require.Equal(t, 403, taskRequest139(a, "POST", "/admin/logout", userCookie, wrong, nil).Code)
	require.Equal(t, 403, taskRequest139(a, "POST", "/admin/logout", userCookie, logout, map[string]string{"Origin": "http://evil.test"}).Code)
	require.Equal(t, 404, taskRequest139(a, "GET", "/admin/logout", userCookie, nil, nil).Code)
	out := taskRequest139(a, "POST", "/admin/logout", userCookie, logout, nil)
	require.Equal(t, 303, out.Code)
	require.Equal(t, "/", out.Header().Get("Location"))
	userID, err := uuid.Parse(userCookie)
	require.NoError(t, err)
	_, err = admin.Authenticate(context.Background(), a.store, userID)
	require.ErrorIs(t, err, admin.ErrUnauthorized)
	require.Equal(t, 401, taskRequest139(a, "POST", "/admin/logout", userCookie, logout, nil).Code)
	next := taskRequest139(a, "GET", "/admin", userCookie, nil, nil)
	require.Equal(t, 200, next.Code)
	require.Contains(t, next.Body.String(), `action="/admin/login"`)
	// Another account's session survives; the administrator can also use HTML logout.
	require.Equal(t, 200, taskRequest139(a, "GET", "/admin", a.cookie, nil, nil).Code)
	adminLogout := url.Values{"csrf_token": {taskField139(t, other, "csrf_token")}, "submission_token": {taskField139(t, other, "submission_token")}}
	require.Equal(t, 303, taskRequest139(a, "POST", "/admin/logout", a.cookie, adminLogout, nil).Code)
}

// TestForeignMediaManagementRequiresRoot checks media reads and writes with a real ordinary session.
func TestForeignMediaManagementRequiresRoot(t *testing.T) {
	a := taskApp139(t)
	_, err := a.store.SaveUser(context.Background(), db.SaveUserOpts{Username: "listener", Password: "test-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	session, err := admin.Login(context.Background(), a.store, "listener", "test-password", false)
	require.NoError(t, err)
	for _, path := range []string{"/second/manage/track/12", "/second/manage/track/12/edit", "/second/manage/track/12/review?action=delete", "/second/manage/artist/10", "/second/manage/album/11"} {
		require.Equal(t, 403, taskRequest139(a, "GET", path, session.ID.String(), nil, nil).Code, path)
		require.Equal(t, 200, taskRequest139(a, "GET", path, a.cookie, nil, nil).Code, path)
	}
	for _, path := range []string{"/second/manage/track/12/metadata", "/second/manage/track/12/confirm"} {
		require.Equal(t, 403, taskRequest139(a, "POST", path, session.ID.String(), url.Values{}, nil).Code, path)
	}
}

// TestDeniedUserRequestsPreserveOtherSessionTickets exercises quota isolation through the production router.
func TestDeniedUserRequestsPreserveOtherSessionTickets(t *testing.T) {
	a := newProfileTestApp(t)
	_, err := a.store.SaveUser(context.Background(), db.SaveUserOpts{Username: "listener", Password: "test-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	session, err := admin.Login(context.Background(), a.store, "listener", "test-password", false)
	require.NoError(t, err)
	page := taskRequest139(a, "GET", "/account", a.cookie, nil, nil)
	require.Equal(t, 200, page.Code)
	form := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "submission_token": {taskField139(t, page, "submission_token")}, "profile_slug": {"default"}, "display_name": {"Default"}, "slug": {"default"}}
	for i := 0; i < 500; i++ {
		forbidden := taskRequest139(a, "GET", "/admin", session.ID.String(), nil, nil)
		require.Equal(t, 403, forbidden.Code)
		require.Contains(t, forbidden.Body.String(), `href="/admin/sign-out?return=%2Fadmin"`)
	}
	// The administrator can still submit the form issued before the repeated user requests.
	require.Equal(t, 303, taskRequest139(a, "POST", "/admin/profile/1/save", a.cookie, form, nil).Code)
	// Quota rotation does not change the ordinary account's approved logout flow.
	confirm := taskRequest139(a, "GET", "/admin/sign-out", session.ID.String(), nil, nil)
	logout := url.Values{"csrf_token": {taskField139(t, confirm, "csrf_token")}, "submission_token": {taskField139(t, confirm, "submission_token")}}
	require.Equal(t, 303, taskRequest139(a, "POST", "/admin/logout", session.ID.String(), logout, nil).Code)
}
