package webui

import (
	"bytes"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
)

// TestHomeCompactTooltips preserves precise accessible bounds while shortening visual labels.
func TestHomeCompactTooltips(t *testing.T) {
	base, err := loadTemplates("/web-assets")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 9, 0, 34, 53, 0, time.UTC)
	intervals := []db.ListenInterval{{From: from, To: from.Add(time.Hour)}}
	tipPattern := regexp.MustCompile(`data-tip="([^"]*)"`)
	for _, lang := range []string{"en", "pt-BR"} {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
		tpl, err := localizedTemplates(base, catalog.Resolve(req))
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ unit, prefix string }{{"hour", "00:34–01:34"}, {"day", "12/09"}, {"month", "Dec/2026"}} {
			prefix := tc.prefix
			if lang == "pt-BR" && tc.unit == "day" {
				prefix = "09/12"
			}
			if lang == "pt-BR" && tc.unit == "month" {
				prefix = "dez/2026"
			}
			for _, minutes := range []bool{true, false} {
				g := buildHomeBars(intervals, []bool{true}, []db.ListenDistribution{{Listens: 2, Seconds: 360}}, minutes)
				g.Unit = tc.unit
				var out bytes.Buffer
				if err := tpl.ExecuteTemplate(&out, "partial/home-bars", g); err != nil {
					t.Fatal(err)
				}
				body := out.String()
				match := tipPattern.FindStringSubmatch(body)
				if len(match) != 2 {
					t.Fatal("missing tooltip")
				}
				got := strings.Join(strings.Fields(html.UnescapeString(match[1])), " ")
				value := "2 plays"
				if lang == "pt-BR" {
					value = "2 reproduções"
				}
				if minutes {
					value = "6.0 min"
					if lang == "pt-BR" {
						value = "6,0 min"
					}
				}
				if got != prefix+" · "+value {
					t.Fatalf("%s %s: %q", lang, tc.unit, got)
				}
				if !strings.Contains(body, `datetime="2026-12-09T00:34:53Z"`) || !strings.Contains(body, "00:34:53") {
					t.Fatal("lost exact accessible bounds")
				}
			}
		}
		// All-time uses the same compact values and explicitly identifies partial intervals.
		g := buildHomeBars(intervals, []bool{true}, []db.ListenDistribution{{Listens: 2, Seconds: 360}}, true)
		g.Strip = true
		g.Unit = "day"
		var out bytes.Buffer
		if err := tpl.ExecuteTemplate(&out, "partial/home-bars", g); err != nil {
			t.Fatal(err)
		}
		match := tipPattern.FindStringSubmatch(out.String())
		if len(match) != 2 || strings.Contains(match[1], "00:34:53") || strings.Contains(match[1], "360 s") || !strings.Contains(match[1], "partial") && !strings.Contains(match[1], "parcial") {
			t.Fatal("all-time tooltip must be compact and identify partial intervals")
		}
	}
}

// TestAllTimeIntervalLabels covers every adaptive unit and clipped/cross-year boundaries.
func TestAllTimeIntervalLabels(t *testing.T) {
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
		locale := catalog.Resolve(req)
		for _, tc := range []struct{ unit, from, to, en, pt string }{
			{"day", "2026-12-09", "2026-12-09", "12/09", "09/12"},
			{"week", "2026-12-07", "2026-12-13", "12/07–13", "07–13/12"},
			{"week", "2026-12-07", "2026-12-07", "12/07", "07/12"},
			{"week", "2026-11-30", "2026-12-06", "11/30–12/06", "30/11–06/12"},
			{"week", "2026-12-28", "2027-01-03", "12/28/2026–01/03/2027", "28/12/2026–03/01/2027"},
			{"month", "2026-12-01", "2026-12-09", "Dec/2026", "dez/2026"},
			{"quarter", "2026-10-07", "2026-12-09", "Q4/2026", "4º tri/2026"},
			{"quarter", "2024-02-29", "2024-03-31", "Q1/2024", "1º tri/2024"},
			{"year", "2026-01-01", "2026-12-09", "2026", "2026"},
			{"year", "2020-07-01", "2024-12-09", "2020–2024", "2020–2024"},
		} {
			from, err := time.Parse("2006-01-02", tc.from)
			if err != nil {
				t.Fatal(err)
			}
			to, err := time.Parse("2006-01-02", tc.to)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.en
			if lang == "pt-BR" {
				want = tc.pt
			}
			if got := homeIntervalLabel(locale, from, to, tc.unit); got != want {
				t.Fatalf("%s %s: %q want %q", lang, tc.unit, got, want)
			}
		}
	}
}
