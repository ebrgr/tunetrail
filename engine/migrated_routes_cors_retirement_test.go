package engine

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

// TestMigratedRoutesKeepRetiredCORSPathsClosed inventories the router and probes every former route with all methods.
func TestMigratedRoutesKeepRetiredCORSPathsClosed(t *testing.T) {
	// Configuration loads once per process; use a fresh process to exercise global CORS.
	if os.Getenv("TUNETRAIL_TEST_CORS_345") != "1" {
		binary, err := os.Executable()
		require.NoError(t, err)
		cmd := exec.Command(binary, "-test.run=^TestMigratedRoutesKeepRetiredCORSPathsClosed$", "-test.count=1")
		cmd.Env = append(os.Environ(), "TUNETRAIL_TEST_CORS_345=1")
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
		return
	}
	require.Equal(t, []string{"https://dashboard.example"}, cfg.AllowedOrigins())
	a := newProfileTestApp(t)
	checkRetiredRoutes351(t, a)
	expected := map[string]bool{}
	for _, path := range []string{"/config", "/profiles", "/profiles/{slug}/", "/export", "/profiles/{slug}/export", "/health", "/profiles/{slug}/stats"} {
		expected["GET "+path] = false
	}
	for _, route := range []string{"PUT /relay/permissions", "DELETE /relay/permissions", "POST /relay/resume"} {
		method, path, _ := strings.Cut(route, " ")
		expected[method+" /profiles/{slug}"+path] = false
	}
	require.Len(t, expected, 10)
	require.NoError(t, chi.Walk(a.router.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		require.False(t, strings.HasPrefix(route, "/apis/web/"), method+" "+route)
		if relative, ok := strings.CutPrefix(route, "/apis/tunetrail/v1"); ok {
			if _, exists := expected[method+" "+relative]; exists {
				expected[method+" "+relative] = true
			}
		}
		return nil
	}))
	for route, found := range expected {
		require.True(t, found, "missing migrated route: "+route)
		_, path, _ := strings.Cut(route, " ")
		path = strings.TrimSuffix(strings.NewReplacer("{slug}", "default", "{id}", "1").Replace(path), "/")
		for _, suffix := range []string{"", "/", "?period=all_time"} {
			for _, method := range []string{"GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE"} {
				for _, origin := range []string{"", "https://dashboard.example", "https://foreign.example"} {
					req := httptest.NewRequest(method, "http://koito.test/apis/web/v1"+path+suffix, nil)
					req.Header.Set("Origin", origin)
					req.Header.Set("Sec-Fetch-Site", "cross-site")
					req.Header.Set("Access-Control-Request-Method", "GET")
					req.Header.Set("Authorization", "Token first-key")
					req.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: a.cookie})
					w := httptest.NewRecorder()
					a.router.ServeHTTP(w, req)
					require.Equal(t, 404, w.Code, method+" "+req.URL.String())
					require.Empty(t, w.Header().Get("Location"))
				}
			}
		}
	}
	// These machine reads were already migrated and must keep their distinct transport.
	for _, path := range []string{"stats", "listens"} {
		denied := a.request("POST", "/apis/tunetrail/v1/"+path, "", "", false)
		require.Equal(t, 405, denied.Code)
		require.Contains(t, denied.Header().Values("Allow"), "GET")
		w := a.request("GET", "/apis/tunetrail/v1/"+path, "", "first-key", false)
		require.Equal(t, 200, w.Code, w.Body.String())
		if path == "stats" {
			require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		} else {
			require.Empty(t, w.Header().Get("X-RateLimit-Limit"))
		}
	}
}
