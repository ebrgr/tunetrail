package webui

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/ebrgr/tunetrail/internal/i18n"
)

// ISSUE-249: the interval under the period selector follows the page language.
func TestDateRangeIsLocalized(t *testing.T) {
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(pageStore(t), Options{Languages: catalog})
	if err != nil {
		t.Fatal(err)
	}
	paragraph := regexp.MustCompile(`<p class="date-range">([^<]*)</p>`)
	get := func(path, lang string) string {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		match := paragraph.FindStringSubmatch(w.Body.String())
		if w.Code != 200 || match == nil {
			t.Fatal("missing date range", path, lang, w.Code)
		}
		return match[1]
	}
	const day = `\d{2}/\d{2}/\d{4} \d{2}:\d{2}`
	const english = `\d{2} [A-Z][a-z]{2} \d{4} \d{2}:\d{2}`
	// History and rankings share the label; both are checked in each language.
	for _, path := range []string{"/alpha/listens", "/alpha/chart/top/artists"} {
		for _, tc := range []struct{ query, lang, want string }{
			{"?period=all_time", "en", `^All Time$`},
			{"?period=all_time", "pt-BR", `^Todo o período$`},
			{"?period=week", "en", `^` + english + ` – ` + english + `$`},
			{"?period=week", "pt-BR", `^` + day + ` – ` + day + `$`},
			{"?year=2024&month=3", "pt-BR", `^01/03/2024 00:00 – \d{2}/0[34]/2024 \d{2}:\d{2}$`},
		} {
			if got := get(path+tc.query, tc.lang); !regexp.MustCompile(tc.want).MatchString(got) {
				t.Errorf("%s%s %s: date range %q, want %s", path, tc.query, tc.lang, got, tc.want)
			}
		}
	}
}
