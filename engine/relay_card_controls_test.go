package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/stretchr/testify/require"
)

// relayForm268 posts one button of the relay card with the tokens of a fresh page.
func relayForm268(t *testing.T, a *profileTestApp, page, cookie string, profile int32, slug, operation, raw, token string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	document := taskRequest139(a, "GET", page, cookie, nil, nil)
	require.Equal(t, 200, document.Code, document.Body.String())
	form := url.Values{"profile_slug": {slug}, "url": {raw}, "token": {token},
		"csrf_token": {taskField139(t, document, "csrf_token")}, "submission_token": {taskField139(t, document, "submission_token")}}
	return taskRequest139(a, "POST", fmt.Sprintf("/admin/profile/%d/relay/%s", profile, operation), cookie, form, headers)
}

// TestRelayCardSupportsOwnerAndRootControls drives the four buttons as the owner and as an administrator, without JavaScript.
func TestRelayCardSupportsOwnerAndRootControls(t *testing.T) {
	a := taskApp139(t)
	cookie, owner := owner160(t, a)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "/validate-token", r.URL.Path)
		_, _ = fmt.Fprintf(w, `{"valid":%t,"user_name":"fictional"}`, r.Header.Get("Authorization") == "Token good-token")
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	require.NoError(t, a.store.SetRelayPermission(t.Context(), owner.ID, relay.Permission{HostPort: host, HTTP: true}))
	require.NoError(t, a.store.SetRelayPermission(t.Context(), owner.ID, relay.Permission{HostPort: host, Private: true, Prefix: netip.MustParsePrefix("127.0.0.1/32")}))

	for _, actor := range []struct{ name, cookie, page string }{
		{"owner", cookie, "/account/relay"},
		{"administrator", a.cookie, fmt.Sprintf("/admin?section=relay&profile=%d", owner.ID)},
	} {
		t.Run(actor.name, func(t *testing.T) {
			post := func(operation, raw, token string, headers map[string]string) *httptest.ResponseRecorder {
				return relayForm268(t, a, actor.page, actor.cookie, owner.ID, owner.Slug, operation, raw, token, headers)
			}
			read := func(language string) *httptest.ResponseRecorder {
				w := taskRequest139(a, "GET", actor.page, actor.cookie, nil, map[string]string{"Accept-Language": language})
				require.Equal(t, 200, w.Code)
				require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
				return w
			}
			body := read("en").Body.String()
			require.Contains(t, body, "Not configured")
			require.NotContains(t, body, "relay/disable")
			require.NotContains(t, body, "relay/remove")
			require.NotContains(t, body, `name="token" type="password"`)
			require.Contains(t, read("pt-BR").Body.String(), "Não configurado")

			// Test: success and refusal keep what was typed and save nothing.
			before := calls.Load()
			for token, status := range map[string]int{"good-token": 200, "bad-token": 422} {
				w := post("test", server.URL, token, nil)
				require.Equal(t, status, w.Code, w.Body.String())
				require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
				require.Contains(t, w.Body.String(), fmt.Sprintf(`value="%s"`, server.URL))
				require.Contains(t, w.Body.String(), fmt.Sprintf(`value="%s"`, token))
				require.Contains(t, w.Body.String(), "Not configured")
			}
			require.Equal(t, before+2, calls.Load())
			raw, token, err := a.store.GetProfileRelay(t.Context(), owner.ID)
			require.NoError(t, err)
			require.Empty(t, raw+token)
			// The enhanced form replaces only the card and follows the same cache rule.
			w := post("test", server.URL, "good-token", map[string]string{"X-TuneTrail-Partial": "1"})
			require.Equal(t, 200, w.Code)
			require.Equal(t, "profile-relay", w.Header().Get("X-TuneTrail-Fragment"))
			require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
			require.True(t, strings.HasPrefix(strings.TrimSpace(w.Body.String()), "<section"))
			// Addresses that the network rules or the syntax refuse never receive a request.
			before = calls.Load()
			for _, bad := range []string{"http://169.254.169.254", "http://127.0.0.1:1", "file:///etc/passwd", "ftp://relay.test", "http://user:x@relay.test", ""} {
				require.Contains(t, []int{400, 422}, post("test", bad, "good-token", nil).Code, bad)
			}
			require.Equal(t, before, calls.Load())
			require.Equal(t, 400, post("save", "file:///etc/passwd", "typed-token", nil).Code)

			// Save turns on at once; the token is visible to whoever may manage the profile.
			require.Equal(t, 303, post("save", server.URL, "good-token", nil).Code)
			body = read("en").Body.String()
			require.Contains(t, body, "<strong>On</strong>")
			require.Contains(t, body, `type="text" name="token" value="good-token" autocomplete="off"`)
			require.Contains(t, read("pt-BR").Body.String(), "<strong>Ligado</strong>")
			_, _, _, err = a.store.NowPlayingRelayTarget(t.Context(), owner.ID)
			require.NoError(t, err)
			// Turn off keeps the configuration and stops sending; Save turns on again.
			require.Equal(t, 303, post("disable", server.URL, "good-token", nil).Code)
			require.Contains(t, read("pt-BR").Body.String(), "<strong>Desligado</strong>")
			body = read("en").Body.String()
			require.Contains(t, body, "<strong>Off</strong>")
			require.Contains(t, body, `value="good-token"`)
			require.NotContains(t, body, "relay/disable")
			_, _, _, err = a.store.NowPlayingRelayTarget(t.Context(), owner.ID)
			require.Error(t, err)
			require.Equal(t, 303, post("save", server.URL, "good-token", nil).Code)
			require.Contains(t, read("en").Body.String(), "<strong>On</strong>")
			// Delete forgets the configuration, whatever is typed, and stops sending.
			require.Equal(t, 303, post("remove", "", "", nil).Code)
			body = read("en").Body.String()
			require.Contains(t, body, "Not configured")
			require.NotContains(t, body, "good-token")
			_, _, _, err = a.store.NowPlayingRelayTarget(t.Context(), owner.ID)
			require.Error(t, err)
		})
	}
}

// TestRelayControlsDoNotExposeOtherProfileSecrets refuses every button and the visible token outside the owner and the administrators.
func TestRelayControlsDoNotExposeOtherProfileSecrets(t *testing.T) {
	a := taskApp139(t)
	cookie, owner := owner160(t, a)
	require.NoError(t, a.store.SetProfileRelay(t.Context(), 1, "https://default.test", "default-secret"))
	require.NoError(t, a.store.SetProfileRelay(t.Context(), owner.ID, "https://owner.test", "owner-secret"))
	page := taskRequest139(a, "GET", "/account/relay", cookie, nil, nil)
	require.Contains(t, page.Body.String(), "owner-secret")
	require.NotContains(t, page.Body.String(), "default-secret")
	require.Equal(t, 403, taskRequest139(a, "GET", "/admin?section=relay&profile=1", cookie, nil, nil).Code)
	for _, operation := range []string{"save", "test", "disable", "remove"} {
		w := relayForm268(t, a, "/account/relay", cookie, 1, "default", operation, "https://stolen.test", "stolen", nil)
		require.Equal(t, 403, w.Code, operation)
		require.NotContains(t, w.Body.String(), "default-secret")
		// Without a session, or with a player key, the form is refused as well.
		w = taskRequest139(a, "POST", fmt.Sprintf("/admin/profile/%d/relay/%s", owner.ID, operation), "", url.Values{"profile_slug": {owner.Slug}}, map[string]string{"Authorization": "Token first-key"})
		require.Contains(t, []int{401, 403}, w.Code, operation)
	}
	for profile, want := range map[int32][2]string{1: {"https://default.test", "default-secret"}, owner.ID: {"https://owner.test", "owner-secret"}} {
		raw, token, err := a.store.GetProfileRelay(t.Context(), profile)
		require.NoError(t, err)
		require.Equal(t, want, [2]string{raw, token})
	}
	// Turning off one profile leaves the other on.
	require.Equal(t, 303, relayForm268(t, a, "/account/relay", cookie, owner.ID, owner.Slug, "disable", "", "", nil).Code)
	_, _, _, err := a.store.NowPlayingRelayTarget(t.Context(), 1)
	require.NoError(t, err)
}

// TestRelayExceptionsRemoved keeps the approval route and the exceptions section out of the product.
func TestRelayExceptionsRemoved(t *testing.T) {
	a := taskApp139(t)
	page := taskRequest139(a, "GET", "/admin/settings/network", a.cookie, nil, nil)
	require.NotContains(t, page.Body.String(), "relay-exceptions")
	form := url.Values{"profile": {"1"}, "operation": {"preview"}}
	require.Contains(t, []int{403, 404, 405}, taskRequest139(a, "POST", "/admin/settings/relay", a.cookie, form, nil).Code)
}
