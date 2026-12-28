package webui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/testfixtures"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/summary"
)

func TestRewindSQLiteAndSummaryService(t *testing.T) {
	s := pageStore(t)
	for _, listen := range []struct {
		profile, track int32
		at             string
	}{
		{1, 1, "2025-12-31T23:59:59Z"}, {1, 1, "2026-01-01T00:00:00Z"}, {1, 1, "2026-01-15T12:00:00Z"}, {1, 1, "2026-01-31T23:59:59Z"}, {1, 1, "2026-02-01T00:00:00Z"},
		{1, 3, "2026-01-20T00:00:00Z"}, {1, 3, "2026-01-21T00:00:00Z"}, {1, 3, "2026-01-22T00:00:00Z"}, {2, 1, "2026-01-05T00:00:00Z"},
	} {
		at, err := time.Parse(time.RFC3339, listen.at)
		if err != nil {
			t.Fatal(err)
		}
		testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: listen.profile, TrackID: listen.track, Time: at})
	}
	h, err := NewHandler(s, Options{Now: func() time.Time { return time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	path := "/alpha/rewind?year=2026&month=1&tz=UTC"
	w := pageRequest(h, path)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	// Compare the browser with the preserved summary service rather than the retired adapter.
	data, err := summary.GenerateSummary(db.WithProfile(t.Context(), 1), s, 1, db.Timeframe{Year: 2026, Month: 1, Timezone: time.UTC}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if data.Plays != 6 || data.MinutesListened != 15 || data.UniqueTracks != 2 || data.UniqueAlbums != 2 || data.UniqueArtists != 2 || data.NewTracks != 1 || data.NewAlbums != 1 || data.NewArtists != 1 || math.Abs(float64(data.AvgPlaysPerDay)-6.0/31) > 0.00001 {
		t.Fatalf("unexpected summary: %+v", data)
	}
	if len(data.TopTracks) != 2 || len(data.TopAlbums) != 2 || len(data.TopArtists) != 2 {
		t.Fatalf("rankings: %+v", data)
	}
	for _, expected := range []string{`data-plays="6"`, `data-minutes="15"`, fmt.Sprintf(`data-average-plays="%.6f"`, data.AvgPlaysPerDay), "Your January 2026 Rewind", "Alpha Track", "Exclusive Beta Track", `name="tz" value="UTC"`, "&lt;script&gt;"} {
		if !strings.Contains(body, expected) {
			t.Errorf("missing %q", expected)
		}
	}
	if strings.Contains(body, "<script>alert(1)</script>") || strings.Contains(body, "ZgotmplZ") || strings.Contains(body, "(9 minutes)") {
		t.Fatal("invalid escaping or show_time off")
	}
	timed := pageRequest(h, path+"&show_time=1").Body.String()
	if !strings.Contains(timed, "(9 minutes)") || !strings.Contains(timed, `data-plays="6"`) {
		t.Fatal("show_time should change presentation only")
	}
	beta := pageRequest(h, "/beta/rewind?year=2026&month=1&tz=UTC").Body.String()
	if !strings.Contains(beta, `data-plays="1"`) || strings.Contains(beta, "Exclusive Beta Track") {
		t.Fatal("profile scope leaked")
	}
	empty := pageRequest(h, "/empty/rewind?year=2026&month=1&tz=UTC").Body.String()
	if !strings.Contains(empty, "Not enough data") {
		t.Fatal("empty period not shown")
	}
	for _, bad := range []string{"/alpha/rewind?year=2026&month=13", "/alpha/rewind?year=2027", "/alpha/rewind?show_time=2", "/alpha/rewind?year=2025&year=2026"} {
		if got := pageRequest(h, bad).Code; got != 400 {
			t.Errorf("%s: %d", bad, got)
		}
	}
	if !IsPage("/alpha/rewind") {
		t.Fatal("rewind must be dispatched to Go")
	}
}

type brokenRewind struct{ ReadStore }

func (s brokenRewind) GetFirstListenUnix(context.Context) (int64, error) {
	return 0, errors.New("private SQL detail")
}
func TestRewindFirstListenError(t *testing.T) {
	h, err := NewHandler(brokenRewind{pageStore(t)}, Options{Now: func() time.Time { return time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	w := pageRequest(h, "/alpha/rewind?year=2026&month=1&tz=UTC")
	if w.Code != 500 || strings.Contains(w.Body.String(), "private SQL detail") {
		t.Fatalf("unexpected error response: %d %s", w.Code, w.Body.String())
	}
}

// An empty history reaches the pages as db.ErrNotFound from the real store: it
// must render normally and must not be logged as a failure (ISSUE-231).
func TestEmptyHistoryIsNotAFirstActivityError(t *testing.T) {
	s := pageStore(t)
	if _, err := s.GetFirstListenUnix(db.WithProfile(context.Background(), 3)); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("empty history error = %v, want db.ErrNotFound", err)
	}
	h, err := NewHandler(s, Options{Now: func() time.Time { return time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	var logged strings.Builder
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)
	for _, path := range []string{"/empty/rewind?year=2026&month=1&tz=UTC", "/empty/chart/top/tracks?period=all_time&tz=UTC"} {
		if w := pageRequest(h, path); w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if strings.Contains(logged.String(), "first activity failed") {
		t.Fatalf("empty history logged as a failure: %s", logged.String())
	}
}

func TestRewindLimitsRankingsToFive(t *testing.T) {
	s := pageStore(t)
	for i := 4; i <= 9; i++ {
		for _, q := range []string{
			fmt.Sprintf(`INSERT INTO artists(id) VALUES(%d)`, i),
			fmt.Sprintf(`INSERT INTO artist_aliases VALUES(%d,'Artist %d','User',1)`, i, i),
			fmt.Sprintf(`INSERT INTO releases(id,various_artists) VALUES(%d,0)`, i),
			fmt.Sprintf(`INSERT INTO release_aliases VALUES(%d,'Album %d','User',1)`, i, i),
			fmt.Sprintf(`INSERT INTO artist_releases VALUES(%d,%d,1)`, i, i),
			fmt.Sprintf(`INSERT INTO tracks(id,release_id,duration) VALUES(%d,%d,60)`, i, i),
			fmt.Sprintf(`INSERT INTO track_aliases VALUES(%d,'Track %d','User',1)`, i, i),
			fmt.Sprintf(`INSERT INTO artist_tracks VALUES(%d,%d,1)`, i, i),
		} {
			if err := s.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: int32(i), Time: time.Date(2026, 1, i, 0, 0, 0, 0, time.UTC)})
	}
	result, err := summary.GenerateSummary(context.Background(), s, 1, db.Timeframe{Year: 2026, Month: 1, Timezone: time.UTC}, "", time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if result.Plays != 6 || len(result.TopArtists) != 5 || len(result.TopAlbums) != 5 || len(result.TopTracks) != 5 {
		t.Fatalf("ranking limits: %+v", result)
	}
	for _, entry := range result.TopTracks {
		if entry.Item.ListenCount != 1 || entry.Item.TimeListened != 60 {
			t.Fatalf("tie stats: %+v", entry)
		}
	}
}

// TestRewindAdjacentYears preserves presentation and clamps unavailable months.
func TestRewindAdjacentYears(t *testing.T) {
	now := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	first := time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC)
	p := &RewindPage{Year: 2025, Month: 12}
	buildRewindChoices(p, url.Values{"tz": {"UTC"}, "show_time": {"1"}}, "/alpha/rewind", now, &first)
	if p.PreviousYear.URL != "" {
		t.Fatal("previous year before first listen")
	}
	u, err := url.Parse(p.NextYear.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("year") != "2026" || u.Query().Get("month") != "10" || u.Query().Get("tz") != "UTC" || u.Query().Get("show_time") != "1" {
		t.Fatalf("invalid next year URL: %s", u)
	}
	p = &RewindPage{Year: 2026, Month: 10}
	buildRewindChoices(p, url.Values{"tz": {"UTC"}}, "/alpha/rewind", now, &first)
	u, err = url.Parse(p.PreviousYear.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("year") != "2025" || u.Query().Get("month") != "10" || p.NextYear.URL != "" {
		t.Fatalf("invalid year boundary: %+v", p)
	}
}

// TestRewindDecemberAvailability checks civil dates, annual navigation and new histories.
func TestRewindDecemberAvailability(t *testing.T) {
	for _, tc := range []struct {
		at, zone string
		latest   int
		partial  bool
	}{
		{"2026-11-30T23:00:00Z", "UTC", 2025, false},
		{"2026-12-01T00:00:00Z", "UTC", 2026, true},
		{"2026-12-31T23:59:59Z", "UTC", 2026, true},
		{"2027-01-01T00:00:00Z", "UTC", 2026, false},
		{"2026-11-30T23:00:00Z", "Asia/Tokyo", 2026, true},
		{"2026-12-01T00:00:00Z", "America/Sao_Paulo", 2025, false},
	} {
		t.Run(tc.at+tc.zone, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			now := at.In(loc)
			first := time.Date(2025, 4, 1, 0, 0, 0, 0, loc)
			base := url.Values{"tz": {tc.zone}, "show_time": {"1"}}
			p := &RewindPage{Year: tc.latest}
			buildRewindChoices(p, base, "/alpha/rewind", now, &first)
			if len(p.Years) == 0 || p.Years[0].Label != fmt.Sprint(tc.latest) || !p.Years[0].Current || p.Years[0].InProgress != tc.partial || p.Yearly.Disabled || p.NextYear.URL != "" {
				t.Fatalf("annual choices: %+v", p)
			}
			if tc.latest == 2026 {
				if p.PreviousYear.URL == "" {
					t.Fatal("missing previous year")
				}
				older := &RewindPage{Year: 2025}
				buildRewindChoices(older, base, "/alpha/rewind", now, &first)
				u, err := url.Parse(older.NextYear.URL)
				if err != nil {
					t.Fatal(err)
				}
				if u.Query().Get("year") != "2026" || u.Query().Has("month") || u.Query().Get("tz") != tc.zone || u.Query().Get("show_time") != "1" {
					t.Fatalf("next annual year: %s", u)
				}
			}
			// A profile first active this year gains its first annual option in December.
			first = time.Date(now.Year(), 1, 1, 0, 0, 0, 0, loc)
			fresh := &RewindPage{Year: now.Year(), Month: 10}
			buildRewindChoices(fresh, base, "/alpha/rewind", now, &first)
			if fresh.Yearly.Disabled == tc.partial {
				t.Fatalf("new history yearly mode: %+v", fresh.Yearly)
			}
		})
	}
}

// TestRewindDecemberHTML reuses the partial-period notice on both the choice and heading.
func TestRewindDecemberHTML(t *testing.T) {
	h, err := NewHandler(pageStore(t), Options{Now: func() time.Time { return time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	w := pageRequest(h, "/alpha/rewind?year=2026&tz=Asia/Tokyo")
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	for _, want := range []string{"aria-current=\"date\">2026" + inProgressMark + "</span>", `<p>So far</p>`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("missing %s", want)
		}
	}
	w = pageRequest(h, "/alpha/rewind?year=2025&tz=Asia/Tokyo")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "2026"+inProgressMark+"</a>") {
		t.Fatal("partial year link missing")
	}
}

// inProgressMark is the partial-clock marker rendered for a year in progress (ISSUE-284).
const inProgressMark = "<span class=\"rewind-in-progress\" title=\"So far\"\n      aria-label=\"So far\">◔</span>"

// TestRewindMissingAlbum261 keeps valid discoveries visible and localizes period-only counts without JS.
func TestRewindMissingAlbum261(t *testing.T) {
	s := pageStore(t)
	if err := s.Exec(`INSERT INTO recordings(id) VALUES(200);
 INSERT INTO occurrences(id,recording_id,presented_title) VALUES(200,200,'A very long standalone title <script> & discovery');
 INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(200,0,'Artist',1);
 INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES(1,200,1768003200,180);`); err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(s, Options{Languages: catalog, Now: func() time.Time { return time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		req := httptest.NewRequest("GET", "/alpha/rewind?year=2026&month=1&tz=UTC", nil)
		req.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: lang})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		body := w.Body.String()
		for _, want := range []string{`rewind-discoveries-title`, `100`, `href="/alpha/track/200"`, `&lt;script&gt;`, `class="rewind-discovery-leader"`, `width="64"`, `rewind-statistics-title`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q", lang, want)
			}
		}
		if strings.Contains(body, "Not enough data") || strings.Contains(body, "<script> & discovery") {
			t.Fatal("missing release hid report or escaped title was lost")
		}
		if lang == "pt-BR" && (!strings.Contains(body, ">Descobertas</h2>") || !strings.Contains(body, "Sem dados") || !strings.Contains(body, "100,0%")) {
			t.Fatal("missing Portuguese discoveries")
		}
		if lang == "en" && (!strings.Contains(body, ">Discoveries</h2>") || !strings.Contains(body, "No data") || !strings.Contains(body, "100.0%")) {
			t.Fatal("missing English discoveries")
		}
	}
	// A profile with an undated occurrence has heard it, but cannot claim a dated first listen.
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,200,0)`); err != nil {
		t.Fatal(err)
	}
	body := pageRequest(h, "/alpha/rewind?year=2026&month=1&tz=UTC").Body.String()
	if !strings.Contains(body, "0.0%") || strings.Contains(body, `href="/alpha/track/200"`) {
		t.Fatal("undated evidence did not remove the discovery leader")
	}
}
