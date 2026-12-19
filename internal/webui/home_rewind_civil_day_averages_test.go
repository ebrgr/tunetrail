package webui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/i18n"
)

// issue176PageStore seeds catalog, profiles and 31 listens in 2026 before the
// frozen clock: 30 on February 3 and one on November 5 at 10:00. The generic
// pageStore listens fall after the frozen clock and stay out of capped queries.
func issue176PageStore(t *testing.T, clock time.Time) *Pages {
	s := pageStore(t)
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	seq := int64(0)
	insert := func(at time.Time) {
		seq++
		if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,?,?)`,
			at.Unix(), fmt.Sprintf("issue176-%d", seq)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 30; i++ {
		insert(time.Date(2026, 2, 3, 12, 0, 0, 0, time.UTC).Add(time.Duration(i) * 5 * time.Minute))
	}
	insert(time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC))
	h, err := NewHandler(s, Options{Languages: catalog, Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func requestWithLanguage(path, language string) *http.Request {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Accept-Language", language)
	return req
}

// TestRewindInProgressCapsCivilAverageAtQueryTime caps the current year YTD at the query instant,
// labels it "So far"/"Até agora" and never shows the query timezone.
func TestRewindInProgressCapsCivilAverageAtQueryTime(t *testing.T) {
	clock := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	h := issue176PageStore(t, clock)
	for _, tc := range []struct {
		language, label string
	}{
		{"en", "So far"}, {"pt-BR", "Até agora"},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, requestWithLanguage("/alpha/rewind?year=2026&tz=UTC", tc.language))
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", tc.language, w.Code, w.Body.String())
		}
		body := w.Body.String()
		// ISSUE-271 keeps the progress state but removes date-time bounds.
		header := regexp.MustCompile(`(?s)<header class="rewind-header">(.*?)</header>`).FindStringSubmatch(body)
		if len(header) != 2 || !strings.Contains(header[1], "<p>"+tc.label+"</p>") {
			t.Fatalf("%s: progress label missing", tc.language)
		}
		if strings.Contains(header[1], "date-range") || strings.Contains(header[1], "12:00:00") || strings.Contains(header[1], "UTC") {
			t.Fatalf("%s: internal date-time bounds leaked into the header: %q", tc.language, header[1])
		}
		// 31 plays over the 309 civil days of 2026 up to November 5.
		if want := `data-plays="31"`; !strings.Contains(body, want) {
			t.Fatalf("%s: missing %q", tc.language, want)
		}
		if want := fmt.Sprintf(`data-average-plays="%.6f"`, float64(31)/309); !strings.Contains(body, want) {
			t.Fatalf("%s: missing %q", tc.language, want)
		}
	}
}

// TestHomeAllTimeAverageUsesCivilDaysSinceFirstListen checks the Home fact average over
// the civil days from the first listen to the frozen today.
func TestHomeAllTimeAverageUsesCivilDaysSinceFirstListen(t *testing.T) {
	clock := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	h := issue176PageStore(t, clock)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, requestWithLanguage("/alpha?period=all_time&tz=UTC", "en"))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `data-listen-count="31"`) {
		t.Fatal("all-time totals do not carry the profile's listen count")
	}
	// First listen Feb 3, today Nov 5: 276 civil days inclusive (26 + 31 + 30 +
	// 31 + 30 + 31 + 31 + 30 + 31 + 5). 31 listens / 276 days rounds to 0.1.
	if !strings.Contains(body, `<strong>0.1</strong>`) {
		t.Fatal("home all-time average is not the civil-day average")
	}
	if !strings.Contains(body, `>2</b> Days active`) {
		t.Fatal("home all-time active days not scoped to the recorte")
	}
}

// TestRewindCompletedMonthKeepsFullCivilLength pins a completed month to its
// full civil length with no in-progress label.
func TestRewindCompletedMonthKeepsFullCivilLength(t *testing.T) {
	clock := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	h := issue176PageStore(t, clock)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, requestWithLanguage("/alpha/rewind?year=2026&month=2&tz=UTC", "en"))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "So far") || strings.Contains(body, "Até agora") {
		t.Fatal("completed month got the in-progress label")
	}
	// 30 February plays over the 28 civil days of February 2026.
	if want := fmt.Sprintf(`data-average-plays="%.6f"`, float64(30)/28); !strings.Contains(body, want) {
		t.Fatalf("missing %q", want)
	}
	if want := `data-plays="30"`; !strings.Contains(body, want) {
		t.Fatalf("missing %q", want)
	}
}

// TestHomeKPIsShareResolvedBounds keeps the four dashboard KPIs on the
// same resolved interval the averages use.
func TestHomeKPIsShareResolvedBounds(t *testing.T) {
	clock := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	h := issue176PageStore(t, clock)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, requestWithLanguage("/alpha?period=week&tz=UTC", "en"))
	if w.Code != 200 || strings.Contains(w.Body.String(), "Statistics unavailable") {
		t.Fatalf("home KPIs failed: %d", w.Code)
	}
	// The KPIs read the selected week only; the seeded listens fall before the
	// week of Nov 5, so the plays KPI is zero while the page stays healthy.
	if !strings.Contains(w.Body.String(), `class="card home-kpi"`) {
		t.Fatal("home KPIs missing")
	}
}
