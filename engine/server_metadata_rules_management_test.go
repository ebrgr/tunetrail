package engine

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// rulesForm270 reads the session tokens of the server rules section and fills them with the given fields.
func rulesForm270(t *testing.T, a *profileTestApp, cookie string, fields ...string) url.Values {
	t.Helper()
	page := taskRequest139(a, "GET", "/admin/settings/rules", cookie, nil, nil)
	require.Equal(t, 200, page.Code, page.Body.String())
	form := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "submission_token": {taskField139(t, page, "submission_token")}}
	for i := 0; i+1 < len(fields); i += 2 {
		form.Set(fields[i], fields[i+1])
	}
	return form
}

func suffixRule193(pattern string) []string {
	return []string{"field", "title", "operation", "suffix", "pattern", pattern, "replacement", "", "origin", ""}
}

// TestMetadataRulesAdminFlow creates, previews, turns on, orders and deletes a server rule with plain
// forms in the server configuration, and corrects a listen that another account's player sends.
func TestMetadataRulesAdminFlow(t *testing.T) {
	a := taskApp139(t)
	owner, p := owner160(t, a)
	_, err := a.store.SaveApiKey(t.Context(), db.SaveApiKeyOpts{Key: "owner270-key", ProfileID: p.ID})
	require.NoError(t, err)
	send := func(track string, stamp int64) {
		t.Helper()
		w := a.request("POST", "/apis/listenbrainz/1/submit-listens", listenBody("single", track, stamp), "owner270-key", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		resolveFixtureHistory(t, a)
	}
	stamp := time.Now().Add(-time.Hour).Unix()
	send("First [Official Video]", stamp)
	post := func(action string, fields ...string) *httptest.ResponseRecorder {
		t.Helper()
		return taskRequest139(a, "POST", "/admin/settings/rules/"+action, a.cookie, rulesForm270(t, a, a.cookie, fields...), nil)
	}
	rules := func() []ingest.Rule {
		t.Helper()
		stored, err := a.store.MetadataRules(t.Context())
		require.NoError(t, err)
		return stored
	}

	out := post("save", suffixRule193(" [Official Video]")...)
	require.Equal(t, 303, out.Code, out.Body.String())
	require.Equal(t, "/admin/settings/rules", out.Header().Get("Location"))
	rule := rules()[0]
	require.False(t, rule.Active)
	require.Equal(t, " [Official Video]", rule.Pattern, "spaces are part of the text")
	page := taskRequest139(a, "GET", "/admin/settings/rules", a.cookie, nil, nil).Body.String()
	require.Contains(t, page, "Rule saved. A new or changed rule is off")
	require.Contains(t, page, `<samp class="rules-text"> [Official Video]</samp>`)
	require.Contains(t, page, "The catalog is shared")
	require.Contains(t, page, `href="/admin/settings/rules" aria-current="page"`, "a section of the server configuration")
	require.Contains(t, page, fmt.Sprintf(`href="/admin/settings/rules?preview=%d#rules-preview"`, rule.ID))
	require.Contains(t, page, `<option value="`, "origins seen in other profiles are suggested")
	require.NotContains(t, page, "Save configuration", "the rules have no setting fields")
	section := page[strings.Index(page, `class="metadata-rules"`):strings.Index(page, "</main>")]
	require.NotContains(t, section, "data-enhance", "the section works without scripts")
	require.NotContains(t, section, "<script")
	for _, form := range regexp.MustCompile(`(?s)<form\b[^>]*>.*?</form>`).FindAllString(section, -1) {
		require.Contains(t, form, `method="post"`)
		require.Contains(t, form, `name="csrf_token"`)
		require.NotContains(t, form, "profile_slug")
	}

	// The preview reads the listens of every profile.
	preview := taskRequest139(a, "GET", fmt.Sprintf("/admin/settings/rules?preview=%d", rule.ID), a.cookie, nil, nil)
	require.Equal(t, 200, preview.Code, preview.Body.String())
	body := preview.Body.String()
	for _, want := range []string{`id="rules-preview"`, "Rules that are on, plus rule 1.", "Nothing is saved", "Listens read: 1.",
		"Matched by a rule: 1.", `<samp class="rules-text">First [Official Video]</samp>`, `<samp class="rules-text">First</samp>`,
		"A new catalog entry would be created.", "No nearby listen: it would be recorded.", "Existing track:"} {
		require.Contains(t, body, want)
	}
	require.False(t, rules()[0].Active)

	id, revision := strconv.FormatInt(rule.ID, 10), strconv.FormatInt(rule.Revision, 10)
	require.Equal(t, 303, post("active", "rule", id, "revision", revision, "active", "1").Code)
	require.True(t, rules()[0].Active)
	send("Second [Official Video]", stamp+100)
	track := func(title string) int {
		n, err := a.store.Count(`SELECT count(*) FROM listens l JOIN occurrences o ON o.id=l.track_id
			LEFT JOIN tracks_with_title t ON t.id=o.legacy_track_id WHERE l.profile_id=? AND coalesce(o.presented_title,t.title)=?`, p.ID, title)
		require.NoError(t, err)
		return n
	}
	require.Equal(t, 1, track("Second"), "the administrator's rule corrects another account's listen")
	require.Equal(t, 1, track("First [Official Video]"), "history keeps its text")

	require.Equal(t, 303, post("save", suffixRule193(" (Live)")...).Code)
	second := rules()[1]
	require.Equal(t, 303, post("move", "rule", strconv.FormatInt(second.ID, 10), "direction", "up").Code)
	require.Equal(t, second.ID, rules()[0].ID)
	require.Equal(t, 303, post("move", "rule", strconv.FormatInt(second.ID, 10), "direction", "down").Code)
	require.Equal(t, second.ID, rules()[1].ID)

	// Editing turns the rule off; the page that showed the old revision can no longer turn it on.
	edit := append(suffixRule193(" [Video]"), "rule", id, "revision", revision)
	require.Equal(t, 303, post("save", edit...).Code)
	require.False(t, rules()[0].Active)
	stale := post("active", "rule", id, "revision", revision, "active", "1")
	require.Equal(t, 409, stale.Code)
	require.Contains(t, stale.Body.String(), "data changed")
	require.Contains(t, stale.Body.String(), `id="rules-list"`)
	require.False(t, rules()[0].Active)

	require.Equal(t, 400, post("delete", "rule", id).Code, "deletion needs the confirmation")
	require.Equal(t, 303, post("delete", "rule", id, "confirm", "1").Code)
	require.Len(t, rules(), 1)
	empty := taskRequest139(a, "GET", "/admin/settings/rules?preview=active", a.cookie, nil, nil)
	require.Equal(t, 200, empty.Code)
	require.Contains(t, empty.Body.String(), "No recent listen matches these rules.")

	// Rules remain a server section; the health center no longer repeats profile navigation.
	health := taskRequest139(a, "GET", fmt.Sprintf("/admin/health?profile=%d", p.ID), a.cookie, nil, nil)
	require.Equal(t, 200, health.Code)
	require.NotContains(t, health.Body.String(), `href="/admin/settings/rules"`)
	require.Contains(t, health.Body.String(), `class="underline-tabs health-tabs"`)
	ownHealth := taskRequest139(a, "GET", fmt.Sprintf("/admin/health?profile=%d", p.ID), owner, nil, nil)
	require.NotContains(t, ownHealth.Body.String(), "settings/rules")

	portuguese := taskRequest139(a, "GET", fmt.Sprintf("/admin/settings/rules?preview=%d", second.ID), a.cookie, nil,
		map[string]string{"Accept-Language": "pt-BR"})
	for _, want := range []string{"Regras de metadados", "O catálogo é compartilhado", "Remover sufixo", "Nada é gravado", "Criar regra"} {
		require.Contains(t, portuguese.Body.String(), want)
	}
}

// TestMetadataRulesRefusedForms reports a refused form in the section, keeps what was typed and stores
// nothing. The largest accepted texts fit the form limit, and the limit counts the whole server.
func TestMetadataRulesRefusedForms(t *testing.T) {
	a := taskApp139(t)
	post := func(action string, fields ...string) *httptest.ResponseRecorder {
		t.Helper()
		return taskRequest139(a, "POST", "/admin/settings/rules/"+action, a.cookie, rulesForm270(t, a, a.cookie, fields...), nil)
	}
	count := func() int {
		rules, err := a.store.MetadataRules(t.Context())
		require.NoError(t, err)
		return len(rules)
	}
	for name, fields := range map[string][]string{
		"blank":       {"field", "title", "operation", "suffix", "pattern", "  ", "replacement", "", "origin", ""},
		"too long":    {"field", "title", "operation", "suffix", "pattern", strings.Repeat("a", 201), "replacement", "", "origin", ""},
		"field":       {"field", "mbid", "operation", "suffix", "pattern", "kept-text", "replacement", "", "origin", ""},
		"replacement": {"field", "title", "operation", "prefix", "pattern", "kept-text", "replacement", "x", "origin", ""},
		"unknown":     append(suffixRule193("kept-text"), "active", "1"),
		"bad id":      append(suffixRule193("kept-text"), "rule", "0", "revision", "1"),
		"old field":   append(suffixRule193("kept-text"), "profile_slug", "default"),
	} {
		out := post("save", fields...)
		require.Equal(t, 400, out.Code, name)
		require.Contains(t, out.Body.String(), "Check the rule.", name)
		require.Contains(t, out.Body.String(), `id="rules-new"`, name)
		require.Zero(t, count(), name)
	}
	kept := post("save", "field", "release", "operation", "prefix", "pattern", "kept-text", "replacement", "x", "origin", "my player")
	for _, want := range []string{`value="kept-text"`, `value="x"`, `value="my player"`, `value="release" selected`, `value="prefix" selected`} {
		require.Contains(t, kept.Body.String(), want)
	}
	for _, action := range []string{"active", "move", "delete"} {
		require.Equal(t, 400, post(action, "rule", "x").Code, action)
	}
	wide := strings.Repeat("𝄞", 200)
	out := post("save", "field", "title", "operation", "replace", "pattern", wide, "replacement", strings.Repeat("𝄢", 200), "origin", wide)
	require.Equal(t, 303, out.Code, out.Body.String())
	for n := 1; n < ingest.MaxRules; n++ {
		_, err := a.store.SaveMetadataRule(t.Context(), ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.RemoveSuffix, Pattern: "x"})
		require.NoError(t, err)
	}
	fullPage := taskRequest139(a, "GET", "/admin/settings/rules", a.cookie, nil, nil)
	require.Equal(t, 200, fullPage.Code, fullPage.Body.String())
	full := fullPage.Body.String()
	require.Contains(t, full, "The server already has the maximum number of rules.")
	require.NotContains(t, full, "Create rule")
	// A direct submission is refused too, with the same explanation.
	out = post("save", suffixRule193("one more")...)
	require.Equal(t, 400, out.Code)
	// Once in the error message and once in place of the new rule form.
	require.Equal(t, 2, strings.Count(out.Body.String(), "The server already has the maximum number of rules."))
	require.NotContains(t, out.Body.String(), "Check the rule.")
	require.Equal(t, ingest.MaxRules, count())
	for _, query := range []string{"preview=", "preview=x", "preview=-1", "preview=1&preview=2", "other=1"} {
		require.Equal(t, 400, taskRequest139(a, "GET", "/admin/settings/rules?"+query, a.cookie, nil, nil).Code, query)
	}
	require.Equal(t, 404, taskRequest139(a, "GET", "/admin/settings/rules?preview=999999", a.cookie, nil, nil).Code)
	// The settings form cannot be posted to the rules section.
	settings := rulesForm270(t, a, a.cookie, "tab", "rules", "revision", strings.Repeat("0", 64))
	require.Equal(t, 400, taskRequest139(a, "POST", "/admin/settings/save", a.cookie, settings, nil).Code)
}

// TestMetadataRulesAdminOnly refuses the section and every rule action to accounts that are not
// administrators, and the account pages no longer offer rules.
func TestMetadataRulesAdminOnly(t *testing.T) {
	a := taskApp139(t)
	owner, p := owner160(t, a)
	other := ordinarySession161(t, a)
	rule, err := a.store.SaveMetadataRule(t.Context(), ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.RemoveSuffix,
		Pattern: "server-pattern"})
	require.NoError(t, err)
	require.NoError(t, a.store.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, true))
	rule.Active = true
	id, revision := strconv.FormatInt(rule.ID, 10), strconv.FormatInt(rule.Revision, 10)
	actions := map[string][]string{
		"save":   append(suffixRule193("changed"), "rule", id, "revision", revision),
		"active": {"rule", id, "revision", revision, "active", "0"},
		"move":   {"rule", id, "direction", "up"},
		"delete": {"rule", id, "confirm", "1"},
	}
	adminForm := func(fields ...string) url.Values { return rulesForm270(t, a, a.cookie, fields...) }
	for name, cookie := range map[string]string{"owner": owner, "ordinary": other} {
		for _, path := range []string{"/admin/settings/rules", "/admin/settings/rules?preview=active"} {
			out := taskRequest139(a, "GET", path, cookie, nil, nil)
			require.GreaterOrEqual(t, out.Code, 400, "%s %s", name, path)
			require.NotContains(t, out.Body.String(), "server-pattern", name)
		}
		// Tokens of the account page: authorization refuses before the form is read.
		page := taskRequest139(a, "GET", "/account/keys", cookie, nil, nil)
		for action, fields := range actions {
			form := url.Values{"csrf_token": {taskField139(t, page, "csrf_token")}, "submission_token": {taskField139(t, page, "submission_token")}}
			for i := 0; i+1 < len(fields); i += 2 {
				form.Set(fields[i], fields[i+1])
			}
			out := taskRequest139(a, "POST", "/admin/settings/rules/"+action, cookie, form, nil)
			require.GreaterOrEqual(t, out.Code, 400, "%s %s", name, action)
			require.NotContains(t, out.Body.String(), "server-pattern", name)
		}
		// The account has no rules tab; the old address leads back to the account.
		account := taskRequest139(a, "GET", "/account", cookie, nil, nil).Body.String()
		require.NotContains(t, account, "/account/rules")
		old := taskRequest139(a, "GET", "/account/rules", cookie, nil, nil)
		require.Equal(t, 303, old.Code, name)
		require.Equal(t, "/account", old.Header().Get("Location"), name)
		// The old profile routes are gone.
		for action := range actions {
			out := taskRequest139(a, "POST", fmt.Sprintf("/admin/profile/%d/rules/%s", p.ID, action), cookie, adminForm(), nil)
			require.GreaterOrEqual(t, out.Code, 400, "%s %s old route", name, action)
		}
	}
	// Administrators are sent from the old address to the server section.
	old := taskRequest139(a, "GET", "/account/rules?preview=active", a.cookie, nil, nil)
	require.Equal(t, 303, old.Code)
	require.Equal(t, "/admin/settings/rules", old.Header().Get("Location"))
	require.NotContains(t, taskRequest139(a, "GET", "/account", a.cookie, nil, nil).Body.String(), "/account/rules")

	// Without a session, a token or the right origin nothing changes.
	route := "/admin/settings/rules/delete"
	form := adminForm(actions["delete"]...)
	require.GreaterOrEqual(t, taskRequest139(a, "POST", route, "", form, nil).Code, 401)
	foreign := rulesForm270(t, a, a.cookie, actions["delete"]...)
	foreign.Set("csrf_token", "x")
	require.Equal(t, 403, taskRequest139(a, "POST", route, a.cookie, foreign, nil).Code)
	form = adminForm(actions["delete"]...)
	require.Equal(t, 403, taskRequest139(a, "POST", route, a.cookie, form, map[string]string{"Origin": "https://evil.test"}).Code)
	visitor := taskRequest139(a, "GET", "/admin/settings/rules", "", nil, nil)
	require.Contains(t, visitor.Body.String(), `name="password"`)
	require.NotContains(t, visitor.Body.String(), "server-pattern")
	rules, err := a.store.MetadataRules(t.Context())
	require.NoError(t, err)
	require.Equal(t, []ingest.Rule{rule}, rules)
}

// TestMetadataRuleService requires a live administrator session below the HTTP layer.
func TestMetadataRuleService(t *testing.T) {
	a := taskApp139(t)
	ownerCookie, _ := owner160(t, a)
	user := func(cookie string) *models.User {
		identity, err := admin.Authenticate(t.Context(), a.store, uuidOf193(t, cookie))
		require.NoError(t, err)
		return identity.User
	}
	root := user(a.cookie)
	rule := ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.RemoveSuffix, Pattern: "x"}
	saved, err := admin.SaveMetadataRule(t.Context(), a.store, root, rule)
	require.NoError(t, err)
	for name, actor := range map[string]*models.User{"owner": user(ownerCookie), "ordinary": user(ordinarySession161(t, a))} {
		_, _, err := admin.MetadataRules(t.Context(), a.store, actor)
		require.ErrorIs(t, err, admin.ErrForbidden, name)
		_, err = admin.SaveMetadataRule(t.Context(), a.store, actor, rule)
		require.ErrorIs(t, err, admin.ErrForbidden, name)
		require.ErrorIs(t, admin.SetMetadataRuleActive(t.Context(), a.store, actor, saved.ID, saved.Revision, true), admin.ErrForbidden, name)
		require.ErrorIs(t, admin.MoveMetadataRule(t.Context(), a.store, actor, saved.ID, true), admin.ErrForbidden, name)
		require.ErrorIs(t, admin.DeleteMetadataRule(t.Context(), a.store, actor, saved.ID), admin.ErrForbidden, name)
		_, err = admin.PreviewMetadataRules(t.Context(), a.store, actor, 0)
		require.ErrorIs(t, err, admin.ErrForbidden, name)
	}
	_, _, err = admin.MetadataRules(t.Context(), a.store, nil)
	require.ErrorIs(t, err, admin.ErrUnauthorized)
	// A user object without a live session, such as an ingestion identity, cannot manage rules.
	stale := *root
	require.NoError(t, a.store.DeleteSession(t.Context(), root.SessionID))
	_, _, err = admin.MetadataRules(t.Context(), a.store, &stale)
	require.Error(t, err)
	rules, err := a.store.MetadataRules(t.Context())
	require.NoError(t, err)
	require.Equal(t, []ingest.Rule{saved}, rules)
}

// uuidOf193 reads the session ID carried by a test cookie.
func uuidOf193(t *testing.T, cookie string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(cookie)
	require.NoError(t, err)
	return id
}
