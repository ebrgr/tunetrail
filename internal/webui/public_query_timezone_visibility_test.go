package webui

import (
	"html"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestPublicPagesHideQueryTimezone walks the public pages rendered with
// a distinctive non-UTC zone and fails when the zone name, its abbreviation or
// a numeric offset shows up in visible text or tooltips. Invisible script
// carriers (data-timezone, machine datetime attributes, hidden tz inputs) are
// exempt and stripped before scanning.
func TestPublicPagesHideQueryTimezone(t *testing.T) {
	clock := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	loc, err := time.LoadLocation("Asia/Kathmandu")
	if err != nil {
		t.Fatal(err)
	}
	markers := []string{"Asia/Kathmandu", "Kathmandu", clock.In(loc).Format("MST"), "+0545", "+05:45", "NPT"}
	h := issue176PageStore(t, clock)
	pages := []string{
		"/alpha?period=all_time&tz=Asia/Kathmandu",
		"/alpha/listens?period=all_time&tz=Asia/Kathmandu",
		"/alpha/chart/top/artists?period=all_time&tz=Asia/Kathmandu",
		"/alpha/chart/top/albums?period=all_time&tz=Asia/Kathmandu",
		"/alpha/chart/top/tracks?period=all_time&tz=Asia/Kathmandu",
		"/alpha/artist/1?tz=Asia/Kathmandu",
		"/alpha/album/1?tz=Asia/Kathmandu",
		"/alpha/track/1?tz=Asia/Kathmandu",
		"/alpha/rewind?year=2026&tz=Asia/Kathmandu",
		"/alpha/rewind?year=2026&month=2&tz=Asia/Kathmandu",
	}
	captions := map[string]string{"en": "Daily listening activity", "pt-BR": "Atividade diária de reprodução"}
	for _, language := range []string{"en", "pt-BR"} {
		for _, path := range pages {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, requestWithLanguage(path, language))
			if w.Code != 200 {
				t.Fatalf("%s (%s): %d", path, language, w.Code)
			}
			visible := stripInvisibleZoneCarriers(w.Body.String())
			// Templates escape characters like "+" into entities; decode so the
			// scan sees what a user reads.
			visible = html.UnescapeString(visible)
			for _, marker := range markers {
				// ISSUE-315 explicitly shows the selected timezone on Home only.
				if marker == "" || strings.HasPrefix(path, "/alpha?") {
					continue
				}
				if i := strings.Index(visible, marker); i >= 0 {
					t.Errorf("%s (%s): zone marker %q visible near %q", path, language, marker, excerpt(visible, i))
				}
			}
			if strings.Contains(path, "artist/1") || strings.HasPrefix(path, "/alpha?") || strings.Contains(path, "album/1") || strings.Contains(path, "track/1") {
				if !strings.Contains(visible, captions[language]) {
					t.Errorf("%s (%s): localized activity caption %q missing", path, language, captions[language])
				}
			}
		}
	}
}

// stripInvisibleZoneCarriers removes the markup that may legitimately carry the
// query zone without showing it: hidden inputs, the data-timezone script
// attribute, machine-readable datetime attributes and navigation/asset URLs.
// data-tip and title stay, because they are tooltips a user can read.
func stripInvisibleZoneCarriers(body string) string {
	body = regexp.MustCompile(`(?s)<input[^>]*>`).ReplaceAllString(body, "")
	for _, attr := range []string{"datetime", "data-timezone", "href", "src", "srcset", "action", "poster"} {
		body = regexp.MustCompile(attr+`="[^"]*"`).ReplaceAllString(body, attr+`=""`)
	}
	return body
}

func excerpt(s string, i int) string {
	from := max(i-60, 0)
	to := min(i+80, len(s))
	return s[from:to]
}
