package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/i18n"
)

// TestHomeBadgesLocalizeApprovedPeakCard checks real HTML against a fixed civil date.
func TestHomeBadgesLocalizeApprovedPeakCard(t *testing.T) {
	store := pageStore(t)
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := store.Exec(`DELETE FROM listens; INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES (1,1,1796644800,180);`); err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(store, Options{Languages: catalog, Now: func() time.Time { return at.AddDate(0, 0, 2) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ lang, weekday, date string }{
		{"en", "Monday", "December 7"},
		{"pt-BR", "Segunda-feira", "7 de dezembro"},
	} {
		req := httptest.NewRequest("GET", "/alpha?period=all_time&tz=UTC&lang="+tc.lang, nil)
		req.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: tc.lang})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		body := w.Body.String()
		if w.Code != 200 || strings.Count(body, `class="home-kpi-badge`) != 2 {
			t.Fatalf("%s: missing two peak badges", tc.lang)
		}
		if strings.Contains(body, "home-kpi-day-badge") || strings.Contains(body, ">Pico ·") || strings.Contains(body, ">Peak ·") {
			t.Fatal("badges must not repeat the peak or most-active-day labels")
		}
		for _, want := range []string{tc.weekday, tc.date, `class="home-kpi-date" datetime="2026-12-07"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s: missing %s", tc.lang, want)
			}
		}
	}
	empty := pageRequest(h, "/empty?period=all_time").Body.String()
	if strings.Contains(empty, `class="home-kpi-badge`) {
		t.Fatal("empty data must not invent a peak badge")
	}
}
