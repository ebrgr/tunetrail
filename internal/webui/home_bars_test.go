package webui

import (
	"context"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// TestHomeIntervalsCoverRollingPeriods proves calendar clipping and DST coverage.
func TestHomeIntervalsCoverRollingPeriods(t *testing.T) {
	for _, zone := range []string{"America/New_York", "America/Sao_Paulo", "Asia/Kathmandu"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		for _, at := range []time.Time{
			time.Date(2024, 3, 10, 12, 17, 0, 0, loc),
			time.Date(2024, 11, 3, 12, 17, 0, 0, loc),
			time.Date(2018, 11, 4, 12, 17, 0, 0, loc),
		} {
			for _, period := range []db.Period{db.PeriodDay, db.PeriodWeek, db.PeriodMonth, db.PeriodYear, db.PeriodAllTime} {
				from, to := db.TimeframeToTimeRangeAt(db.Timeframe{Period: period, Timezone: loc}, at)
				first := db.CivilDayStart(at.AddDate(-60, -2, -1))
				intervals, partial := homeIntervals(db.Timeframe{Period: period, From: from, To: to, Timezone: loc, Resolved: true}, first)
				limit := 32
				if period == db.PeriodAllTime {
					from, limit = first, 24
				}
				if len(intervals) == 0 || len(intervals) > limit || len(partial) != len(intervals) || !intervals[0].From.Equal(from) || !intervals[len(intervals)-1].To.Equal(to.Add(time.Second)) {
					t.Fatalf("%s %s: coverage %+v", zone, period, intervals)
				}
				for i, b := range intervals {
					if !b.From.Before(b.To) || (i > 0 && !b.From.Equal(intervals[i-1].To)) {
						t.Fatalf("%s %s: discontinuity %+v", zone, period, intervals)
					}
				}
			}
		}
	}
}

// TestHomeDistributionTotals verifies inclusive bounds, zero buckets and scoped duration fallback.
func TestHomeDistributionTotals(t *testing.T) {
	s := pageStore(t)
	if err := s.Exec(`DELETE FROM listens;
 INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES
 (1,1,1704067200,1), (1,1,1704153600,0), (1,1,1704326399,NULL),
 (1,1,1704326400,900), (2,1,1704067200,999);`); err != nil {
		t.Fatal(err)
	}
	from := time.Unix(1704067200, 0).UTC()
	tf := db.Timeframe{Period: db.PeriodWeek, From: from, To: from.Add(3*24*time.Hour - time.Second), Timezone: time.UTC, Resolved: true}
	ctx := db.WithProfile(context.Background(), 1)
	got, count, err := readHomeKPIs(ctx, s, tf)
	if err != nil {
		t.Fatal(err)
	}
	wantSeconds, err := s.CountTimeListened(ctx, tf)
	if err != nil {
		t.Fatal(err)
	}
	if count != 3 || got[0].Value != wantSeconds/60 || got[2].Bars != nil {
		t.Fatalf("facts %+v count=%d seconds=%d", got, count, wantSeconds)
	}
	var seconds, plays int64
	for i, row := range got[0].Bars.Rows {
		seconds += row.Seconds
		plays += got[1].Bars.Rows[i].Count
	}
	if seconds != wantSeconds || plays != count || len(got[0].Bars.Rows) != 3 || got[0].Bars.Rows[1].Height != "0.000" {
		t.Fatalf("distribution: %+v seconds=%d plays=%d", got[0].Bars, seconds, plays)
	}
	intervals, _ := homeIntervals(tf, time.Time{})
	if _, err := s.GetListenDistribution(ctx, []db.ListenInterval{{From: from, To: from}}); err == nil {
		t.Fatal("accepted empty interval")
	}
	if _, err := s.GetListenDistribution(ctx, append(intervals, intervals[0])); err == nil {
		t.Fatal("accepted overlapping intervals")
	}
}

// TestHomeBarsMarkup keeps the new charts accessible without moving existing sections.
func TestHomeBarsMarkup(t *testing.T) {
	h, err := NewHandler(pageStore(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	html := pageRequest(h, "/alpha?period=week").Body.String()
	for _, marker := range []string{`class="home-bars-plot"`, `tabindex="0" role="img"`, `class="sr-only home-bars-values"`, `Minutes per interval`, `Plays per interval`, `scope="row"`, `class="home-strip-axis"`, `class="home-strip-highlight"`, ` home-strip-peak`} {
		if !strings.Contains(html, marker) {
			t.Fatalf("missing %s", marker)
		}
	}
	if strings.Count(html, `class="home-bars"`) != 2 {
		t.Fatal("the original minutes and average miniatures must both remain")
	}
	// Only All uses proportional continuous strips; other periods retain columns.
	for _, period := range []string{"day", "week", "month", "year", "all_time"} {
		page := pageRequest(h, "/alpha?period="+period).Body.String()
		count := strings.Count(page, "home-bars-strip")
		if (period == "all_time" && count != 2) || (period != "all_time" && count != 0) {
			t.Fatal("wrong chart mode", period, count)
		}
	}
	facts, totals, hours := strings.Index(html, `class="home-kpis"`), strings.Index(html, `class="stats home-totals"`), strings.Index(html, `class="listening-hours"`)
	if facts < 0 || totals >= facts || facts >= hours {
		t.Fatal("section order changed")
	}
}

// TestHomeDistributionScale compares the new block with its pre-chart reads on real SQLite.
func TestHomeDistributionScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale probe")
	}
	// Kept opt-in alongside the existing home scale fixture.
	if os.Getenv("TUNETRAIL_TEST_HOME_SCALE") != "1" {
		t.Skip("set TUNETRAIL_TEST_HOME_SCALE=1")
	}
	s := pageStore(t)
	ctx := db.WithProfile(context.Background(), 1)
	for _, size := range []int{24000, 300000} {
		if err := s.Exec(`DELETE FROM listens;
 WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<` + strconv.Itoa(size) + `)
 INSERT INTO listens(profile_id,track_id,listened_at,duration_played)
 SELECT 1,1+(i%3),1500000000+i*600,180 FROM n; ANALYZE;`); err != nil {
			t.Fatal(err)
		}
		now := time.Unix(1500000000+int64(size)*600, 0).UTC()
		for _, period := range []db.Period{db.PeriodYear, db.PeriodAllTime} {
			from, to := db.TimeframeToTimeRangeAt(db.Timeframe{Period: period, Timezone: time.UTC}, now)
			tf := db.Timeframe{Period: period, From: from, To: to, Timezone: time.UTC, Resolved: true}
			for _, charts := range []bool{false, true} {
				var samples []float64
				for i := 0; i < 6; i++ {
					start := time.Now()
					values, _, count, _, err := homeValues(ctx, s, tf, charts)
					if err != nil || count == 0 || math.Abs(values[0]-float64(count)*3) > 0.001 {
						t.Fatalf("values=%v count=%d err=%v", values, count, err)
					}
					if !from.IsZero() {
						prior := tf
						prior.To = from.Add(-time.Second)
						prior.From = prior.To.Add(-to.Sub(from))
						if _, _, _, _, err := homeValues(ctx, s, prior, false); err != nil {
							t.Fatal(err)
						}
					}
					if i > 0 {
						samples = append(samples, float64(time.Since(start).Microseconds())/1000)
					}
				}
				sort.Float64s(samples)
				t.Logf("%d %s charts=%v median=%.2fms min=%.2f max=%.2f", size, period, charts, samples[2], samples[0], samples[4])
			}
		}
	}
}

// TestHomeBarsZeroDuration keeps a real zero-duration listen distinct from an empty profile.
func TestHomeBarsZeroDuration(t *testing.T) {
	from := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	intervals := []db.ListenInterval{{From: from, To: from.Add(time.Hour)}}
	bars := buildHomeBars(intervals, []bool{false}, []db.ListenDistribution{{Listens: 1}}, true)
	if bars.Empty || bars.Rows[0].Height != "0.000" {
		t.Fatalf("zero-duration listen: %+v", bars)
	}
}

// TestHomeBarShares315 verifies that each continuous strip uses the metric total, including zero intervals.
func TestHomeBarShares315(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	intervals := []db.ListenInterval{{From: start, To: start.AddDate(0, 1, 0)}, {From: start.AddDate(0, 1, 0), To: start.AddDate(0, 2, 0)}, {From: start.AddDate(0, 2, 0), To: start.AddDate(0, 3, 0)}}
	items := []db.ListenDistribution{{Listens: 1, Seconds: 180}, {Listens: 3, Seconds: 60}, {}}
	for _, minutes := range []bool{false, true} {
		bars := buildHomeBars(intervals, []bool{false, false, false}, items, minutes)
		want := []float64{25, 75, 0}
		if minutes {
			want = []float64{75, 25, 0}
		}
		var sum float64
		for i, row := range bars.Rows {
			sum += row.Share
			if math.Abs(row.Share-want[i]) > .000001 {
				t.Fatalf("minutes=%v row=%d share=%v want=%v", minutes, i, row.Share, want[i])
			}
		}
		if math.Abs(sum-100) > .000001 {
			t.Fatal("strip does not conserve its total", sum)
		}
	}
	empty := buildHomeBars(intervals, []bool{false, false, false}, []db.ListenDistribution{{}, {}, {}}, true)
	for _, row := range empty.Rows {
		if row.Share != 0 || math.IsNaN(row.Share) {
			t.Fatal("zero total invented a segment", row)
		}
	}
}
