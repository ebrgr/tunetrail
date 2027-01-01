package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/webui"
	"github.com/stretchr/testify/require"
)

// TestAutomaticNewsReachesEveryNavigation uses both values in one process, over pages from every place that
// builds the navigation. A place without the value raises no error: the news only stop opening (#163).
func TestAutomaticNewsReachesEveryNavigation(t *testing.T) {
	app := newProfileTestApp(t)
	check := func(handler http.Handler, path string, signedIn bool, status int, want bool) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "http://koito.test"+path, nil)
		if signedIn {
			r.AddCookie(&http.Cookie{Name: "tunetrail_session", Value: app.cookie})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		require.Equal(t, status, w.Code, path)
		require.Equal(t, 1, strings.Count(w.Body.String(), fmt.Sprintf(`data-news-automatic="%t"`, want)), "%s signed in %t", path, signedIn)
	}
	for _, value := range []bool{true, false, true} { // A shared value would keep the last one.
		pages, err := webui.NewHandler(app.store, webui.Options{Sessions: app.store, AutomaticNews: value})
		require.NoError(t, err)
		other, err := webui.NewHandler(app.store, webui.Options{Sessions: app.store, AutomaticNews: !value})
		require.NoError(t, err)
		administration, err := adminui.New(app.store, adminui.Options{ImageCache: TestImageCache(), Imports: TestImports(), TempDir: t.TempDir(), DisableRateLimit: true, AutomaticNews: value})
		require.NoError(t, err)
		for _, signedIn := range []bool{false, true} {
			for _, path := range []string{"/", "/second", "/second/listens", "/second/chart/top/artists", "/second/rewind"} {
				check(pages, path, signedIn, 200, value)
				check(other, path, signedIn, 200, !value)
			}
			check(pages, "/nobody", signedIn, 404, value)
		}
		// Without a session, the pages of the administration build their own navigation.
		check(administration, "/login", false, 200, value)
		check(administration, "/admin", false, 200, value)
		for _, path := range []string{"/admin", "/admin?section=relay&profile=2", "/admin/health?profile=2", "/admin/logs"} {
			check(administration, path, true, 200, value)
		}
	}
	// The router of the server hands the configured value to both handlers.
	require.True(t, cfg.ShowNews())
	check(app.router, "/second", false, 200, true)
	check(app.router, "/login", false, 200, true)
	check(app.router, "/admin/settings", true, 200, true)
}
