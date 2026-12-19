package webui

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/version"
)

// TestNewsAvailableToVisitors verifies the shell carries no history or version catalog.
func TestNewsAvailableToVisitors(t *testing.T) {
	h, err := NewHandler(pageStore(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/alpha"} {
		w := pageRequest(h, path)
		body := w.Body.String()
		for _, want := range []string{`id="news-dialog"`, `aria-labelledby="news-title"`, `method="dialog"`, `data-news-open`, `data-news-current="` + version.Current + `"`, `/web-assets/news.js?v=`} {
			if w.Code != 200 || !strings.Contains(body, want) {
				t.Fatalf("%s missing %s (status %d)", path, want, w.Code)
			}
		}
		for _, unwanted := range []string{`data-news-versions=`, `data-news-version=`, `Player API keys can now read`, `No user-visible changes (ISSUE-`} {
			if strings.Contains(body, unwanted) {
				t.Fatalf("%s embeds history: %s", path, unwanted)
			}
		}
	}
}

// TestNewsPublicAssetRoute exercises the same mount used by anonymous and administrative pages.
func TestNewsPublicAssetRoute(t *testing.T) {
	w := httptest.NewRecorder()
	Assets().ServeHTTP(w, httptest.NewRequest("GET", "/release-notes.json?v="+version.Current+"&lang=en", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Entries":`) || !strings.Contains(w.Header().Get("Cache-Control"), "public") {
		t.Fatalf("public notes: %d %s", w.Code, w.Body.String())
	}
}
