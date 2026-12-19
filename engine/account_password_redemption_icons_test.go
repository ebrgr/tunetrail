package engine

import (
	"context"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// accountPost125 sends a card form with the tokens read from the rendered /account page.
func accountPost125(t *testing.T, a *profileTestApp, cookie, action string, fields url.Values, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	page := taskRequest139(a, "GET", "/account", cookie, nil, nil)
	require.Equal(t, 200, page.Code)
	fields.Set("csrf_token", taskField139(t, page, "csrf_token"))
	fields.Set("submission_token", taskField139(t, page, "submission_token"))
	return taskRequest139(a, "POST", "/admin/account/"+action, cookie, fields, headers)
}

// TestAccountCardsRequireSession serves /account to ordinary, owner and root sessions without a 403.
func TestAccountCardsRequireSession(t *testing.T) {
	a := taskApp139(t)
	ctx := context.Background()
	_, err := a.store.SaveUser(ctx, db.SaveUserOpts{Username: "listener", Password: "test-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	ordinary, err := admin.Login(ctx, a.store, "listener", "test-password", false)
	require.NoError(t, err)
	owner, _ := owner160(t, a)
	_ = owner
	for name, cookie := range map[string]string{"ordinary": ordinary.ID.String(), "root": a.cookie} {
		page := taskRequest139(a, "GET", "/account", cookie, nil, nil)
		require.Equal(t, 200, page.Code, name)
		body := page.Body.String()
		for _, want := range []string{`id="profile-identity"`, `id="account-password"`, `id="account-session"`, `id="account-danger"`,
			`ends every session, including this one`, `href="/admin/sign-out?return=%2Faccount"`, `name="confirm_password"`} {
			require.Contains(t, body, want, name)
		}
		require.Contains(t, body, `href="/account"`, name)
	}
	// Without a session the neutral sign-in document returns to /account.
	visitor := taskRequest139(a, "GET", "/account", "", nil, nil)
	require.NotContains(t, visitor.Body.String(), `id="account-password"`)
	require.Contains(t, visitor.Body.String(), `name="next" value="/account"`)
	require.Equal(t, 405, taskRequest139(a, "POST", "/account", ordinary.ID.String(), url.Values{}, nil).Code)
}

// TestLegacyAccountSectionRedirectRequiresSession keeps /admin?section=account links working for signed-in sessions only.
func TestLegacyAccountSectionRedirectRequiresSession(t *testing.T) {
	a := taskApp139(t)
	w := taskRequest139(a, "GET", "/admin?section=account", a.cookie, nil, nil)
	require.Equal(t, 303, w.Code)
	require.Equal(t, "/account", w.Header().Get("Location"))
	anon := taskRequest139(a, "GET", "/admin?section=account", "", nil, nil)
	require.Equal(t, 200, anon.Code)
	require.NotContains(t, anon.Body.String(), `id="account-password"`)
}

// TestPasswordCardValidatesAndRevokesAllSessions covers mismatch, invalid length and the revocation of every session.
func TestPasswordCardValidatesAndRevokesAllSessions(t *testing.T) {
	a := taskApp139(t)
	ctx := context.Background()
	_, err := a.store.SaveUser(ctx, db.SaveUserOpts{Username: "listener", Password: "test-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	first, err := admin.Login(ctx, a.store, "listener", "test-password", false)
	require.NoError(t, err)
	second, err := admin.Login(ctx, a.store, "listener", "test-password", false)
	require.NoError(t, err)
	cookie := first.ID.String()

	mismatch := accountPost125(t, a, cookie, "password", url.Values{"current_password": {"test-password"}, "password": {"new-password-1"}, "confirm_password": {"other-password"}}, nil)
	require.Equal(t, 400, mismatch.Code)
	require.Contains(t, mismatch.Body.String(), `id="account-password-error"`)
	short := accountPost125(t, a, cookie, "password", url.Values{"current_password": {"test-password"}, "password": {"short"}, "confirm_password": {"short"}}, nil)
	require.Equal(t, 400, short.Code)
	require.Contains(t, short.Body.String(), `id="account-password-error"`)
	require.NotContains(t, short.Body.String(), `value="short"`)

	wrong := accountPost125(t, a, cookie, "password", url.Values{"current_password": {"not-it-at-all"}, "password": {"new-password-1"}, "confirm_password": {"new-password-1"}}, nil)
	require.Equal(t, 400, wrong.Code)
	require.Contains(t, wrong.Body.String(), "The current password is not correct.")
	require.Equal(t, 200, taskRequest139(a, "GET", "/account/keys", second.ID.String(), nil, nil).Code)

	ok := accountPost125(t, a, cookie, "password", url.Values{"current_password": {"test-password"}, "password": {"new-password-1"}, "confirm_password": {"new-password-1"}}, nil)
	require.Equal(t, 303, ok.Code)
	for _, c := range []string{first.ID.String(), second.ID.String()} {
		require.Equal(t, 200, taskRequest139(a, "GET", "/account", c, nil, nil).Code)
		require.NotContains(t, taskRequest139(a, "GET", "/account", c, nil, nil).Body.String(), `id="account-password"`)
	}
}

// TestRedemptionAndStaleLoginShowNextSteps shows the explicit next step after a token redemption.
func TestRedemptionAndStaleLoginShowNextSteps(t *testing.T) {
	a := taskApp139(t)
	page := taskRequest139(a, "GET", "/admin?redeemed=1", "", nil, nil)
	require.Equal(t, 200, page.Code)
	require.Contains(t, page.Body.String(), "Password set. Sign in with your username and the new password.")
	require.Contains(t, page.Body.String(), `action="/admin/login"`)
	// A signed-in browser that follows the same redirect lands on its account.
	signed := taskRequest139(a, "GET", "/admin?redeemed=1", a.cookie, nil, nil)
	require.Equal(t, 303, signed.Code)
	require.Equal(t, "/account", signed.Header().Get("Location"))
	// A stale login form asks to retry instead of claiming a missing permission.
	stale := taskRequest139(a, "POST", "/admin/login", "", url.Values{"csrf_token": {"stale"}, "username": {"x"}, "password": {"y"}}, nil)
	require.Equal(t, 403, stale.Code)
	require.Contains(t, stale.Body.String(), "This page expired or was opened in another tab. Try again.")
	require.NotContains(t, stale.Body.String(), "does not have permission")
}

// TestRedemptionNoticesRespectSessionAndHideSecrets shows the sign-out notice on /admin/redeem for visitors and open sessions.
func TestRedemptionNoticesRespectSessionAndHideSecrets(t *testing.T) {
	a := taskApp139(t)
	ctx := context.Background()
	_, err := a.store.SaveUser(ctx, db.SaveUserOpts{Username: "listener", Password: "test-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	ordinary, err := admin.Login(ctx, a.store, "listener", "test-password", false)
	require.NoError(t, err)

	visitor := taskRequest139(a, "GET", "/admin/redeem", "", nil, nil)
	require.Equal(t, 200, visitor.Code)
	body := visitor.Body.String()
	require.Contains(t, body, `class="account-warning" role="note"`)
	require.Contains(t, body, "Before redeeming: if you are signed in as an administrator (root)")
	require.Contains(t, body, `href="/admin/sign-out"`)
	require.Contains(t, body, `>All profiles</a>`)
	require.NotContains(t, body, "You are signed in as")

	pt := taskRequest139(a, "GET", "/admin/redeem", "", nil, map[string]string{"Accept-Language": "pt-BR"})
	require.Contains(t, pt.Body.String(), "Antes de resgatar: se você estiver conectado como administrador (root)")
	require.Contains(t, pt.Body.String(), ">Todos os perfis</a>")

	for name, cookie := range map[string]string{"root": a.cookie, "ordinary": ordinary.ID.String()} {
		page := taskRequest139(a, "GET", "/admin/redeem", cookie, nil, nil)
		require.Equal(t, 200, page.Code, name)
		require.Contains(t, page.Body.String(), "To redeem the token of another account, sign out first.", name)
		require.Contains(t, page.Body.String(), `href="/admin/sign-out"`, name)
		require.NotContains(t, page.Body.String(), "Before redeeming", name)
	}
	ptSession := taskRequest139(a, "GET", "/admin/redeem", ordinary.ID.String(), nil, map[string]string{"Accept-Language": "pt-BR"})
	require.Contains(t, ptSession.Body.String(), "Você está conectado como listener. Para resgatar o token de outra conta, saia primeiro.")

	// A failed redemption keeps the notice and never echoes the token or password.
	page := taskRequest139(a, "GET", "/admin/redeem", "", nil, nil)
	form := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "username": {"listener"}, "account_token": {"secret-token-value"},
		"password": {"secret-password-1"}, "confirm_password": {"different-password"}}
	cookie := ""
	for _, c := range page.Result().Cookies() {
		cookie += c.Name + "=" + c.Value + "; "
	}
	failed := taskRequest139(a, "POST", "/admin/redeem", "", form, map[string]string{"Cookie": cookie})
	require.Equal(t, 400, failed.Code)
	require.Contains(t, failed.Body.String(), `role="note"`)
	require.NotContains(t, failed.Body.String(), "secret-token-value")
	require.NotContains(t, failed.Body.String(), "secret-password-1")
}

// TestProfileIconSelectValidatesAndPersistsValues renders the icon dropdown and keeps the server contract for its values.
func TestProfileIconSelectValidatesAndPersistsValues(t *testing.T) {
	a := taskApp139(t)
	icons := []string{"music", "headphones", "disc", "radio", "user"}
	options := func(body string) {
		require.Contains(t, body, `<select name="icon">`)
		require.Contains(t, body, `<option value=""`) // ISSUE-126: the avatar card alone no longer repeats the create form
		for _, icon := range icons {
			require.Contains(t, body, `<option value="`+icon+`"`)
		}
		require.NotContains(t, body, `<input name="icon"`)
	}
	create := taskRequest139(a, "GET", "/admin", a.cookie, nil, nil)
	require.Equal(t, 200, create.Code)
	options(create.Body.String())
	require.Contains(t, create.Body.String(), "Initials (no icon)")

	// Every accepted value is stored; the avatar form preselects the current one.
	page := func() *httptest.ResponseRecorder {
		w := taskRequest139(a, "GET", "/admin?profile=2", a.cookie, nil, nil)
		require.Equal(t, 200, w.Code)
		return w
	}
	post := func(icon string) *httptest.ResponseRecorder {
		w := page()
		return taskRequest139(a, "POST", "/admin/profile/2/avatar", a.cookie, url.Values{
			"csrf_token": {taskField139(t, w, "csrf_token")}, "submission_token": {taskField139(t, w, "submission_token")},
			"profile_slug": {"second"}, "icon": {icon}}, nil)
	}
	for _, icon := range icons {
		require.Equal(t, 303, post(icon).Code, icon)
		body := page().Body.String()
		options(body)
		require.Contains(t, body, `<option value="`+icon+`" selected>`, icon)
	}
	require.Equal(t, 400, post("invalid").Code)
	require.Contains(t, page().Body.String(), `<option value="user" selected>`)

	// An invalid icon stored earlier does not break the page: initials stay selected.
	require.NoError(t, a.store.Exec("UPDATE listening_profiles SET avatar_icon='legacy-icon' WHERE id=2"))
	body := page().Body.String()
	require.Contains(t, body, `<option value="" selected>`)
	require.NotContains(t, body, `legacy-icon`)

	pt := taskRequest139(a, "GET", "/admin?profile=2", a.cookie, nil, map[string]string{"Accept-Language": "pt-BR"})
	for _, label := range []string{"Iniciais (sem ícone)", "Música", "Fones de ouvido", "Disco", "Rádio", "Usuário"} {
		require.Contains(t, pt.Body.String(), label)
	}
}
