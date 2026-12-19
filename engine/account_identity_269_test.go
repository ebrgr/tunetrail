package engine

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// identityPost269 saves the identity card with the tokens of a freshly rendered page.
func identityPost269(t *testing.T, a *profileTestApp, cookie, page string, id int32, current, username, name string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	doc := taskRequest139(a, "GET", page, cookie, nil, nil)
	require.Equal(t, 200, doc.Code)
	return taskRequest139(a, "POST", fmt.Sprintf("/admin/profile/%d/save", id), cookie, url.Values{
		"csrf_token": {taskField139(t, doc, "csrf_token")}, "submission_token": {taskField139(t, doc, "submission_token")},
		"profile_slug": {current}, "display_name": {name}, "slug": {username}, "require_login_present": {"1"}}, headers)
}

// names269 reads both stored names of an account.
func names269(t *testing.T, a *profileTestApp, id int32) (username, slug string) {
	t.Helper()
	require.NoError(t, a.store.QueryRow(`SELECT u.username,p.slug FROM users u JOIN listening_profiles p ON p.user_id=u.id WHERE p.id=?`, id).Scan(&username, &slug))
	return username, slug
}

// TestSharedIdentity269 renames the login and the address together and keeps sessions and keys.
func TestSharedIdentity269(t *testing.T) {
	a := taskApp139(t)
	ctx := context.Background()
	owner, p := owner160(t, a)
	_, err := a.store.SaveApiKey(ctx, db.SaveApiKeyOpts{Key: "key-269", ProfileID: p.ID})
	require.NoError(t, err)

	// The account starts outside the rule: the page warns and nothing is converted by reading it.
	page := taskRequest139(a, "GET", "/account", owner, nil, nil).Body.String()
	require.Contains(t, page, `id="profile-identity-differs"`)
	require.Contains(t, page, "owner160")
	require.Contains(t, page, `id="profile-avatar"`)
	require.Contains(t, page, `name="current_password"`)
	require.NoError(t, a.store.UpdateListeningProfile(ctx, p.ID, "Only Name", nil, nil))
	username, slug := names269(t, a, p.ID)
	require.Equal(t, []string{"owner160", p.Slug}, []string{username, slug})

	// The first save converts both and says so; JavaScript gets a redirect, so the page reloads.
	out := identityPost269(t, a, owner, "/account", p.ID, p.Slug, "everton-berger", "Everton Berger ♪", map[string]string{"X-TuneTrail-Partial": "1"})
	require.Equal(t, 303, out.Code, out.Body.String())
	require.Equal(t, "/account", out.Header().Get("Location"))
	username, slug = names269(t, a, p.ID)
	require.Equal(t, []string{"everton-berger", "everton-berger"}, []string{username, slug})
	page = taskRequest139(a, "GET", "/account", owner, nil, nil).Body.String()
	require.Contains(t, page, "The username is now “everton-berger”")
	require.Contains(t, page, "Your profile address: /everton-berger.")
	require.NotContains(t, page, "profile-identity-differs")
	require.Contains(t, page, "Everton Berger ♪")

	_, err = admin.Login(ctx, a.store, "everton-berger", "test-password", false)
	require.NoError(t, err)
	_, err = admin.Login(ctx, a.store, "owner160", "test-password", false)
	require.ErrorIs(t, err, admin.ErrUnauthorized)
	require.Equal(t, 200, taskRequest139(a, "GET", "/everton-berger", "", nil, nil).Code)
	require.Equal(t, 404, taskRequest139(a, "GET", "/"+p.Slug, "", nil, nil).Code)
	byKey, err := a.store.GetProfileByAPIKey(ctx, "key-269")
	require.NoError(t, err)
	require.Equal(t, p.ID, byKey.ID)

	// The administration identity form applies the same username rules.
	require.Equal(t, 400, profileForm332(t, a, owner, p.ID, url.Values{"slug": {"Everton Berger"}}).Code)
	require.Equal(t, 400, profileForm332(t, a, owner, p.ID, url.Values{"slug": {"admin"}}).Code)
	require.Equal(t, 409, profileForm332(t, a, owner, p.ID, url.Values{"slug": {"second"}}).Code)
	require.Equal(t, 303, profileForm332(t, a, owner, p.ID, url.Values{"slug": {"berger"}}).Code)
	username, slug = names269(t, a, p.ID)
	require.Equal(t, []string{"berger", "berger"}, []string{username, slug})
	// A save that keeps the identity still swaps only its card.
	out = identityPost269(t, a, owner, "/account", p.ID, "berger", "berger", "Berger", map[string]string{"X-TuneTrail-Partial": "1"})
	require.Equal(t, 200, out.Code)
	require.Equal(t, "profile-identity", out.Header().Get("X-TuneTrail-Fragment"))
}

// TestSharedIdentityRefusals269 explains each refusal, keeps the draft and changes nothing.
func TestSharedIdentityRefusals269(t *testing.T) {
	a := taskApp139(t)
	owner, p := owner160(t, a)
	_ = ordinarySession161(t, a)
	for _, tc := range []struct{ username, text, suggestion string }{
		{"Everton Berger", "You typed “Everton Berger”.", "Suggestion: everton-berger"},
		{"José_Ávila", "You typed “José_Ávila”.", "Suggestion: jose-avila"},
		{"admin", "“admin” is a reserved word.", ""},
		{"Login", "You typed “Login”.", ""},
		{"♪", "You typed “♪”.", ""},
		{"second", "The username “second” is not available.", ""},     // another profile's address
		{"other161", "The username “other161” is not available.", ""}, // another account's login
	} {
		for _, partial := range []map[string]string{nil, {"X-TuneTrail-Partial": "1"}} {
			out := identityPost269(t, a, owner, "/account", p.ID, p.Slug, tc.username, "Draft Name", partial)
			require.Contains(t, []int{400, 409}, out.Code, tc.username)
			body := out.Body.String()
			require.Contains(t, body, tc.text)
			require.Contains(t, body, `value="`+tc.username+`"`)
			require.Contains(t, body, `value="Draft Name"`)
			require.Contains(t, body, `aria-invalid="true"`)
			if tc.suggestion == "" {
				require.NotContains(t, body, "Suggestion:")
			} else {
				require.Contains(t, body, tc.suggestion)
			}
			require.Equal(t, partial != nil, out.Header().Get("X-TuneTrail-Fragment") == "profile-identity")
		}
	}
	username, slug := names269(t, a, p.ID)
	require.Equal(t, []string{"owner160", p.Slug}, []string{username, slug})
	out := identityPost269(t, a, owner, "/account", p.ID, p.Slug, p.Slug, "  ", nil)
	require.Equal(t, 400, out.Code)
	require.Contains(t, out.Body.String(), "Enter a name of up to 200 characters.")
	// The create form explains the same rule.
	doc := taskRequest139(a, "GET", "/admin", a.cookie, nil, nil)
	out = taskRequest139(a, "POST", "/admin/profile/create", a.cookie, url.Values{"csrf_token": {taskField139(t, doc, "csrf_token")},
		"submission_token": {taskField139(t, doc, "submission_token")}, "display_name": {"Mara"}, "slug": {"Mara Silva"}}, nil)
	require.Equal(t, 400, out.Code)
	require.Contains(t, out.Body.String(), "Suggestion: mara-silva")
}

// TestSharedIdentityAccess269 covers the old routes, the root context and the isolation between accounts.
func TestSharedIdentityAccess269(t *testing.T) {
	a := taskApp139(t)
	owner, p := owner160(t, a)
	other := ordinarySession161(t, a)
	old := taskRequest139(a, "GET", "/account/profile", owner, nil, nil)
	require.Equal(t, 303, old.Code)
	require.Equal(t, "/account", old.Header().Get("Location"))
	require.Contains(t, taskRequest139(a, "GET", "/account/profile", "", nil, nil).Body.String(), `name="username"`)
	base := fmt.Sprintf("/admin?profile=%d", p.ID)
	for _, section := range []string{"account", "profiles"} {
		w := taskRequest139(a, "GET", fmt.Sprintf("/admin?section=%s&profile=%d", section, p.ID), a.cookie, nil, nil)
		require.Equal(t, 303, w.Code)
		require.Equal(t, base, w.Header().Get("Location"))
	}
	require.Equal(t, 404, taskRequest139(a, "POST", "/admin/account/username", owner, url.Values{}, nil).Code)

	// Another user and a visitor change nothing; a wrong CSRF token is refused.
	form := url.Values{"profile_slug": {p.Slug}, "display_name": {"Stolen"}, "slug": {"stolen"}}
	doc := taskRequest139(a, "GET", "/account", other, nil, nil)
	form.Set("csrf_token", taskField139(t, doc, "csrf_token"))
	form.Set("submission_token", taskField139(t, doc, "submission_token"))
	route := fmt.Sprintf("/admin/profile/%d/save", p.ID)
	require.Equal(t, 403, taskRequest139(a, "POST", route, other, form, nil).Code)
	require.Equal(t, 403, taskRequest139(a, "POST", route, owner, form, nil).Code)
	username, slug := names269(t, a, p.ID)
	require.Equal(t, []string{"owner160", p.Slug}, []string{username, slug})

	// The administrator renames the operated account only, without its password card.
	secondName, secondSlug := names269(t, a, 2)
	require.NotContains(t, taskRequest139(a, "GET", base, a.cookie, nil, nil).Body.String(), `name="current_password"`)
	out := identityPost269(t, a, a.cookie, base, p.ID, p.Slug, "by-root", "By Root", nil)
	require.Equal(t, 303, out.Code)
	require.Equal(t, base, out.Header().Get("Location"))
	username, slug = names269(t, a, p.ID)
	require.Equal(t, []string{"by-root", "by-root"}, []string{username, slug})
	n, s := names269(t, a, 2)
	require.Equal(t, []string{secondName, secondSlug}, []string{n, s})
	require.Equal(t, 200, taskRequest139(a, "GET", "/account", owner, nil, nil).Code) // the session stays open
}
