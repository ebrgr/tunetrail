package webui

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/listening"
)

// TestAdaptiveHomeIntervals proves unit changes count partial civil buckets rather than elapsed seconds.
func TestAdaptiveHomeIntervals(t *testing.T) {
	for _, zone := range []string{"UTC", "America/New_York", "Asia/Kathmandu", "America/Sao_Paulo"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Date(2024, 2, 1, 12, 13, 14, 0, loc)
		for _, tc := range []struct {
			days  int
			unit  string
			count int
		}{
			{0, "day", 1}, {1, "day", 2}, {23, "day", 24}, {24, "day", 25}, {30, "day", 31}, {31, "week", 5},
			{160, "week", 24}, {167, "month", 6}, {730, "month", 24}, {731, "quarter", 9}, {2200, "year", 7}, {36500, "year", 21},
		} {
			end := start.AddDate(0, 0, tc.days)
			tf := db.Timeframe{Period: db.PeriodAllTime, To: end, Timezone: loc, Resolved: true}
			rows, partial := homeIntervals(tf, start)
			unit, _ := homeIntervalUnit(tf.Period, start, end.Add(time.Second))
			if unit != tc.unit || len(rows) != tc.count {
				t.Fatalf("%s days=%d unit=%s rows=%d", zone, tc.days, unit, len(rows))
			}
			if !rows[0].From.Equal(start) || !rows[len(rows)-1].To.Equal(end.Add(time.Second)) || !partial[0] || !partial[len(partial)-1] {
				t.Fatal("lost partial bounds")
			}
			for i, r := range rows {
				if !r.From.Before(r.To) || (i > 0 && !rows[i-1].To.Equal(r.From)) {
					t.Fatal("gap or future bucket")
				}
			}
		}
	}
}

// TestAdaptiveHomeConservation reads fictional SQLite ranges across leap days, DST and long histories.
func TestAdaptiveHomeConservation(t *testing.T) {
	s := pageStore(t)
	ctx := db.WithProfile(context.Background(), 1)
	for _, zone := range []string{"UTC", "America/New_York", "Asia/Kathmandu", "America/Sao_Paulo"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		for _, days := range []int{1, 24, 30, 31, 160, 167, 730, 2200, 36500} {
			start := time.Date(2018, 11, 3, 12, 0, 0, 0, loc)
			end := start.AddDate(0, 0, days)
			if err := s.Exec(fmt.Sprintf(`DELETE FROM listens; INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES (1,1,%d,1),(1,1,%d,0),(1,1,%d,121),(1,1,%d,999),(2,1,%d,999);`, start.Unix(), start.Add(time.Hour).Unix(), end.Unix(), end.Add(time.Second).Unix(), start.Unix())); err != nil {
				t.Fatal(err)
			}
			tf := db.Timeframe{Period: db.PeriodAllTime, To: end, Timezone: loc, Resolved: true}
			kpis, count, err := readHomeKPIs(ctx, s, tf)
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range kpis[:2] {
				if k.Bars.TotalCount != count || count != 3 || k.Bars.TotalSeconds != 122 || !k.Bars.Strip || len(k.Bars.Rows) > 32 {
					t.Fatalf("%s days=%d count=%d graph=%+v", zone, days, count, k.Bars)
				}
			}
		}
	}
}

// TestHomeIntensityAndPeaks separates numeric peaks, tied colors and absent duration.
func TestHomeIntensityAndPeaks(t *testing.T) {
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var intervals []db.ListenInterval
	var partial []bool
	items := []db.ListenDistribution{{}, {Listens: 1, Seconds: 100}, {Listens: 2, Seconds: 81}, {Listens: 3, Seconds: 100}, {Listens: 4, Seconds: 1}, {Listens: 5}}
	for i := range items {
		intervals = append(intervals, db.ListenInterval{From: start.AddDate(0, 0, i), To: start.AddDate(0, 0, i+1)})
		partial = append(partial, false)
	}
	plays := buildHomeBars(intervals, partial, items, false)
	minutes := buildHomeBars(intervals, partial, items, true)
	for i, r := range plays.Rows {
		want := 0
		if i > 0 {
			want = 6 - i
		}
		if r.Level != want {
			t.Fatalf("%d level=%d", i, r.Level)
		}
	}
	if plays.Peak.Count != 5 || plays.Ties != 1 || minutes.Peak.Seconds != 100 || minutes.Ties != 2 || !minutes.Peak.From.Equal(intervals[1].From) || minutes.Rows[2].Level != 1 {
		t.Fatal("numeric tie selection failed")
	}
	if !plays.Rows[5].Peak || !minutes.Rows[1].Peak || minutes.Rows[2].Peak || minutes.Rows[3].Peak {
		t.Fatal("only the first numeric peak should have a visual marker")
	}
	for _, value := range []int64{0, 1, math.MaxInt64} {
		g := buildHomeBars(intervals[:1], partial[:1], []db.ListenDistribution{{Listens: 1, Seconds: value}}, true)
		if value == 0 {
			if g.Empty || g.Peak != nil || g.Rows[0].Level != 0 {
				t.Fatal("zero time invented peak")
			}
		} else if g.Peak == nil || g.Rows[0].Level != 1 {
			t.Fatal("equal positive values must be strongest")
		}
	}
	empty := buildHomeBars(intervals[:1], partial[:1], []db.ListenDistribution{{}}, false)
	if !empty.Empty || empty.Peak != nil {
		t.Fatal("empty peak")
	}
}

// TestHomeStripsMarkup also exports reproducible, fictional HTML when explicitly requested.
func TestHomeStripsMarkup(t *testing.T) {
	base, err := loadTemplates("/web-assets")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.Load("../../langs")
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "pt-BR"} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Language", lang)
		tpl, err := localizedTemplates(base, catalog.Resolve(req))
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range []int{2, 3, 24, 25, 31, 32} {
			start := time.Date(2024, 2, 1, 12, 0, 0, 0, time.UTC)
			var intervals []db.ListenInterval
			var partial []bool
			var items []db.ListenDistribution
			for i := 0; i < n; i++ {
				intervals = append(intervals, db.ListenInterval{From: start.AddDate(0, 0, i), To: start.AddDate(0, 0, i+1)})
				partial = append(partial, i == 0 || i == n-1)
				items = append(items, db.ListenDistribution{Listens: int64(i % 6), Seconds: int64((n-i)%6) * 61})
			}
			var out bytes.Buffer
			for _, minutes := range []bool{false, true} {
				g := buildHomeBars(intervals, partial, items, minutes)
				g.Strip = true
				g.Unit = "day"
				if err := tpl.ExecuteTemplate(&out, "partial/home-bars", g); err != nil {
					t.Fatal(err)
				}
			}
			html := out.String()
			if strings.Count(html, `home-strip-highlight`) != 2 || strings.Count(html, ` home-strip-peak`) != 2 {
				t.Fatal("each all-time measure needs one visible peak callout")
			}
			if strings.Count(html, `tabindex="0" role="img"`) != n*2 || strings.Count(html, `class="sr-only home-bars-values"`) != 2 || strings.Contains(html, "ZgotmplZ") {
				t.Fatal("missing accessible values")
			}
			if dir := os.Getenv("TUNETRAIL_TEST_STRIP_HTML"); dir != "" {
				page := `<!doctype html><html lang="` + lang + `" data-theme="pearl"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/web-assets/themes.css"><link rel="stylesheet" href="/web-assets/ui.css"><body><main style="max-width:960px;margin:auto;padding:16px"><h1>Quick Facts · fictional fixture</h1><div class="card home-kpi">` + html + `</div></main></body></html>`
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.html", lang, n)), []byte(page), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	h, err := NewHandler(pageStore(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := pageRequest(h, "/alpha?period=all_time")
	if response.Code != 200 || strings.Count(response.Body.String(), "home-bars-strip") != 2 || strings.Contains(response.Body.String(), "home-time-strips") {
		t.Fatal("all-time layout failed")
	}
	// Each strip follows its original metric instead of creating another card.
	html := response.Body.String()
	minutes, average, peak := strings.Index(html, "Listening time (minutes)"), strings.Index(html, "Average plays / day"), strings.Index(html, "Plays on most active day")
	first := strings.Index(html, `class="home-bars home-bars-strip"`)
	second := strings.LastIndex(html, `class="home-bars home-bars-strip"`)
	if !(minutes < first && first < average && average < second && second < peak) || strings.Count(html, `class="card home-kpi`) != 3 {
		t.Fatal("strips must remain in the original minutes and average cards")
	}
	if strings.Contains(html, "<summary>View values</summary>") || strings.Contains(html, "home-bars-heading") || strings.Contains(html, "home-bars-legend") {
		t.Fatal("compact charts must not add descriptive visual blocks")
	}
}

// homeDistributionProbe counts reads while retaining the actual SQLite implementation.
type homeDistributionProbe struct {
	listening.StatsStore
	calls int
}

func (s *homeDistributionProbe) GetListenDistribution(ctx context.Context, intervals []db.ListenInterval) ([]db.ListenDistribution, error) {
	s.calls++
	return s.StatsStore.GetListenDistribution(ctx, intervals)
}

// TestHomeStripsShareDistribution prevents presentation changes from adding aggregation reads.
func TestHomeStripsShareDistribution(t *testing.T) {
	store := pageStore(t)
	s := &homeDistributionProbe{StatsStore: store}
	ctx := db.WithProfile(context.Background(), 1)
	tf := db.Timeframe{Period: db.PeriodAllTime, To: time.Now(), Timezone: time.UTC, Resolved: true}
	kpis, _, err := readHomeKPIs(ctx, s, tf)
	if err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 || len(kpis) != 3 || !kpis[0].Bars.Strip || !kpis[1].Bars.Strip {
		t.Fatalf("reads=%d", s.calls)
	}
	for i, r := range kpis[0].Bars.Rows {
		other := kpis[1].Bars.Rows[i]
		if !r.From.Equal(other.From) || !r.To.Equal(other.To) {
			t.Fatal("grids differ")
		}
	}
	h, err := NewHandler(store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	html := pageRequest(h, "/empty?period=all_time").Body.String()
	if strings.Count(html, "home-bars-strip") != 2 || strings.Contains(html, "Strongest interval:") {
		t.Fatal("empty strips invented a peak")
	}
}
