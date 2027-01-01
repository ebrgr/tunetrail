package adminui_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

var csrfField = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// TestServerLogs294 covers permission, filters, escaping, no-store, download, the level
// form and the health summary of the server logs (ISSUE-294).
func TestServerLogs294(t *testing.T) {
	ctx := context.Background()
	level := zerolog.GlobalLevel()
	t.Cleanup(func() { logger.SetBaseLevel(level) })
	logger.SetBaseLevel(zerolog.InfoLevel)

	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "admin", Password: "original-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "maria", Password: "original-password", Role: models.UserRoleUser})
	require.NoError(t, err)

	ring := logger.NewRing(1000, 1<<20, 64<<10)
	log := zerolog.New(logger.Capture(ring, io.Discard))
	const evil = `<script>alert(1)</script>`
	log.Info().Str("type", "access").Str("component", "engine").Str("request_id", "req1").Str("profile", "maria").Msg("first line")
	log.Warn().Str("type", "app").Str("component", evil).Str("profile", evil).Str("request_id", evil).Str("error", "Disk FULL").Msg(evil)
	log.Error().Str("type", "error").Str("component", "internal/db").Str("request_id", "req2").Msg("broken")

	h, err := adminui.New(s, adminui.Options{ImageCache: imagecache.New(t.TempDir()), DisableRateLimit: true, Logs: ring})
	require.NoError(t, err)
	call := func(method, path string, v url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if v != nil {
			body = strings.NewReader(v.Encode())
		}
		req := httptest.NewRequest(method, path, body)
		if v != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Contains(t, w.Header().Get("Cache-Control"), "no-store", path)
		return w
	}
	signIn := func(name string) *http.Cookie {
		form := call("GET", "/login", nil, nil)
		token := csrfField.FindStringSubmatch(form.Body.String())
		require.Len(t, token, 2)
		logged := call("POST", "/admin/login", url.Values{"csrf_token": {token[1]}, "username": {name}, "password": {"original-password"}}, form.Result().Cookies()[0])
		require.Equal(t, 303, logged.Code)
		for _, c := range logged.Result().Cookies() {
			if c.MaxAge >= 0 && c.Value != "" {
				return c
			}
		}
		t.Fatal("no session")
		return nil
	}
	admin, user := signIn("admin"), signIn("maria")

	// Without a session nothing is shown; an ordinary account is refused, including the download and the form.
	anonymous := call("GET", "/admin/logs?level=warn", nil, nil)
	require.Contains(t, anonymous.Body.String(), "Sign in to continue.")
	require.Contains(t, anonymous.Body.String(), `name="next" value="/admin/logs?level=warn"`)
	require.NotContains(t, anonymous.Body.String(), "broken")
	require.NotContains(t, call("GET", "/admin/logs?download=1", nil, nil).Body.String(), "broken")
	for _, path := range []string{"/admin/logs", "/admin/logs?download=1"} {
		denied := call("GET", path, nil, user)
		require.Equal(t, 403, denied.Code, path)
		require.NotContains(t, denied.Body.String(), "broken", path)
	}
	require.Equal(t, 403, call("POST", "/admin/logs/level", url.Values{"action": {"debug"}}, user).Code)
	require.Equal(t, zerolog.InfoLevel, zerolog.GlobalLevel())

	page := call("GET", "/admin/logs", nil, admin)
	require.Equal(t, 200, page.Code)
	body := page.Body.String()
	require.Contains(t, body, "first line")
	require.Contains(t, body, "broken")
	require.Contains(t, body, `href="/admin/logs?request_id=req1"`)
	require.Contains(t, body, `aria-current="page"`)
	// Newest first.
	require.Less(t, strings.Index(body, "broken"), strings.Index(body, "first line"))
	// Hostile values are only ever shown escaped.
	require.NotContains(t, body, evil)
	require.Contains(t, body, "&lt;script&gt;alert(1)&lt;/script&gt;")
	injected := call("GET", "/admin/logs?"+url.Values{"q": {`"><script>x`}}.Encode(), nil, admin)
	require.NotContains(t, injected.Body.String(), `"><script>x`)

	for query, want := range map[string][]string{
		"level=warn":                           {"broken", "alert(1)"},
		"level=error":                          {"broken"},
		"level=trace":                          {"first line", "broken", "alert(1)"},
		"type=access":                          {"first line"},
		"profile=maria":                        {"first line"},
		"q=disk+full":                          {"alert(1)"},
		"request_id=req2":                      {"broken"},
		"level=&type=&profile=&q=&request_id=": {"first line", "broken", "alert(1)"},
	} {
		filtered := call("GET", "/admin/logs?"+query, nil, admin)
		require.Equal(t, 200, filtered.Code, query)
		for _, text := range []string{"first line", "broken", "alert(1)"} {
			const message = `<p class="server-logs-message">`
			found := strings.Contains(filtered.Body.String(), message+text) || text == "alert(1)" && strings.Contains(filtered.Body.String(), message+"&lt;script&gt;")
			require.Equal(t, strings.Contains(strings.Join(want, "|"), text), found, "%s: %s", query, text)
		}
	}
	// The level links keep the other filters and mark the current choice; the form keeps the level.
	chosen := call("GET", "/admin/logs?level=warn&type=app&q=disk", nil, admin).Body.String()
	require.Contains(t, chosen, `href="/admin/logs?level=error&amp;q=disk&amp;type=app"`)
	require.Contains(t, chosen, `href="/admin/logs?q=disk&amp;type=app"`)
	require.Contains(t, chosen, `href="/admin/logs?level=warn&amp;q=disk&amp;type=app" aria-current="true">warn</a>`)
	require.Equal(t, 1, strings.Count(chosen, `aria-current="true"`))
	require.Contains(t, chosen, `<input type="hidden" name="level" value="warn">`)
	require.NotContains(t, chosen, `<select name="level"`)
	require.Contains(t, body, `href="/admin/logs" aria-current="true">All</a>`)
	require.Contains(t, body, `href="/admin/logs?level=trace">trace (SQL)</a>`)
	require.NotContains(t, body, `name="level" value=`)
	require.Regexp(t, `<time datetime="\d{4}-\d\d-\d\dT[^"]+" title="\d{4}-\d\d-\d\d `, body)

	for _, query := range []string{"level=fatal", "type=x", "request_id=a+b", "other=1", "level=info&level=warn", "download=0"} {
		require.Equal(t, 400, call("GET", "/admin/logs?"+query, nil, admin).Code, query)
	}

	download := call("GET", "/admin/logs?level=warn&download=1", nil, admin)
	require.Equal(t, 200, download.Code)
	require.Equal(t, "application/x-ndjson; charset=utf-8", download.Header().Get("Content-Type"))
	require.Contains(t, download.Header().Get("Content-Disposition"), "attachment")
	require.Equal(t, "nosniff", download.Header().Get("X-Content-Type-Options"))
	lines := strings.Split(strings.TrimSuffix(download.Body.String(), "\n"), "\n")
	require.Len(t, lines, 2)
	for _, line := range lines {
		require.True(t, json.Valid([]byte(line)), line)
	}
	require.Contains(t, lines[1], "broken") // oldest first

	// The health document summarizes the last hour for administrators only.
	health := call("GET", "/admin/health", nil, admin)
	require.Equal(t, 200, health.Code, health.Body.String())
	require.Contains(t, health.Body.String(), "Server logs, last hour: 1 errors, 1 warnings")
	require.Contains(t, health.Body.String(), `href="/admin/logs?level=warn"`)
	own := call("GET", "/admin/health", nil, user)
	require.Equal(t, 200, own.Code, own.Body.String())
	require.NotContains(t, own.Body.String(), "/admin/logs")

	// The level form requires the session token.
	token := csrfField.FindStringSubmatch(page.Body.String())
	require.Len(t, token, 2)
	require.Equal(t, 403, call("POST", "/admin/logs/level", url.Values{"action": {"debug"}}, admin).Code)
	require.Equal(t, 400, call("POST", "/admin/logs/level", url.Values{"csrf_token": {token[1]}, "action": {"trace"}}, admin).Code)
	require.Equal(t, zerolog.InfoLevel, zerolog.GlobalLevel())
	started := call("POST", "/admin/logs/level", url.Values{"csrf_token": {token[1]}, "action": {"debug"}}, admin)
	require.Equal(t, 303, started.Code, started.Body.String())
	require.Equal(t, zerolog.DebugLevel, zerolog.GlobalLevel())
	require.Contains(t, call("GET", "/admin/logs", nil, admin).Body.String(), `value="restore"`)
	require.Equal(t, 303, call("POST", "/admin/logs/level", url.Values{"csrf_token": {token[1]}, "action": {"restore"}}, admin).Code)
	require.Equal(t, zerolog.InfoLevel, zerolog.GlobalLevel())
}
