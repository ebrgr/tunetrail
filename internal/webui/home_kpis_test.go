package webui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
)

func TestHomeKPIsPeriodsAndEmptyBaseline(t *testing.T) {
	// Real SQLite reads prove profile scope, inclusive boundaries, zero baselines and all-time.
	s := pageStore(t)
	if err := s.Exec("DELETE FROM listens"); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2024, 3, 11, 12, 0, 0, 0, loc)
	for _, period := range []db.Period{db.PeriodDay, db.PeriodWeek, db.PeriodMonth, db.PeriodYear, db.PeriodAllTime} {
		t.Run(string(period), func(t *testing.T) {
			if err := s.Exec("DELETE FROM listens"); err != nil {
				t.Fatal(err)
			}
			from, to := db.TimeframeToTimeRangeAt(db.Timeframe{Period: period, Timezone: loc}, now)
			tf := db.Timeframe{From: from, To: to, Timezone: loc, Resolved: true}
			ctx := db.WithProfile(context.Background(), 1)
			save := func(profile int32, at time.Time) {
				t.Helper()
				testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: profile, TrackID: 1, Time: at})
			}
			got, count, err := readHomeKPIs(ctx, s, tf)
			if err != nil || count != 0 {
				t.Fatalf("empty: %v %d", err, count)
			}
			for _, k := range got {
				if k.Change != "" || (period != db.PeriodAllTime && k.Direction != "same") {
					t.Fatalf("empty: %+v", k)
				}
			}
			if period != db.PeriodAllTime {
				save(1, from.Add(-time.Second))
				priorOnly, _, err := readHomeKPIs(ctx, s, tf)
				if err != nil {
					t.Fatal(err)
				}
				for _, k := range priorOnly {
					if k.Change != "100" || k.Direction != "less" {
						t.Fatalf("empty current: %+v", k)
					}
				}
				if err := s.Exec("DELETE FROM listens"); err != nil {
					t.Fatal(err)
				}
			}
			save(1, to)
			save(2, to)
			got, count, err = readHomeKPIs(ctx, s, tf)
			if err != nil || count != 1 || got[0].Value != 3 || got[2].Value != 1 || got[2].Date.Format("2006-01-02") != to.Format("2006-01-02") {
				t.Fatalf("values: %+v %d %v", got, count, err)
			}
			if period == db.PeriodAllTime {
				for _, k := range got {
					if k.Change != "" || k.Direction != "" {
						t.Fatalf("all time compares: %+v", k)
					}
				}
				return
			}
			for _, k := range got {
				if k.Change != "" || k.Direction != "" {
					t.Fatalf("zero baseline shows no label: %+v", k)
				}
			}
			save(1, from.Add(-time.Second))
			save(1, from)
			got, count, err = readHomeKPIs(ctx, s, tf)
			if err != nil || count != 2 || got[1].Change != "100" || got[1].Direction != "more" {
				t.Fatalf("adjacent bounds: %+v %d %v", got, count, err)
			}
			save(1, from.Add(-2*time.Second))
			equal, _, err := readHomeKPIs(ctx, s, tf)
			if err != nil || equal[1].Change != "" || equal[1].Direction != "same" {
				t.Fatalf("unchanged KPI: %+v %v", equal, err)
			}
			// A midnight transition keeps distinct local dates and the earliest tied peak.
			if period == db.PeriodDay && (got[2].Value != 1 || !got[2].Date.Equal(db.CivilDayStart(from))) {
				t.Fatalf("DST peak: %+v", got)
			}
		})
	}
}

// TestHomeNowPlayingAppearsBeforePeriodSummary checks the active playback card before historical KPIs.
func TestHomeNowPlayingAppearsBeforePeriodSummary(t *testing.T) {
	// The Home promotes playing metadata once; other profiles never inherit it.
	s := pageStore(t)
	memkv.Store.Set("now-playing:1", listening.NowPlayingEntry{TrackID: 1})
	t.Cleanup(func() { memkv.Store.Delete("now-playing:1") })
	h, err := NewHandler(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	body := pageRequest(h, "/alpha").Body.String()
	playing, summary := strings.Index(body, `class="home-playing"`), strings.Index(body, `class="home-kpis"`)
	if playing < 0 || summary < playing || strings.Count(body, `class="now-dot"`) != 1 {
		t.Fatal("playing must appear once above the summary")
	}
	// ISSUE-084: the idle card stays in the document, hidden and empty, for live updates.
	if empty := pageRequest(h, "/empty").Body.String(); !strings.Contains(empty, `data-now-playing="none"`) || strings.Contains(empty, `class="now-dot"`) {
		t.Fatal("playing leaked to empty profile")
	}
}

func TestHomeHistoricalTotalsAndActivityTooltips(t *testing.T) {
	// Historical totals remain independent of the selected KPI period; the hidden graph keeps its table.
	s := pageStore(t)
	testfixtures.OccurrenceListen(t, s, db.SaveListenOpts{ProfileID: 1, TrackID: 1, Time: time.Date(2000, 1, 1, 12, 0, 0, 0, time.UTC)})
	h, err := NewHandler(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	body := pageRequest(h, "/alpha?period=day").Body.String()
	if !strings.Contains(body, `data-listen-count="4"`) || !strings.Contains(body, `class="stats home-totals"`) {
		t.Fatal("historical totals lost")
	}
	if !strings.Contains(body, `data-tip="`) || !strings.Contains(body, `class="activity-calendar" aria-hidden="true"`) || !strings.Contains(body, "Activity values") {
		t.Fatal("tooltip/table contract lost")
	}
	start, end := strings.Index(body, `class="activity-cells"`), strings.Index(body, `class="activity-footer"`)
	if start < 0 || end < start || strings.Contains(body[start:end], `title="`) {
		t.Fatal("native activity tooltip remains")
	}
}

// TestHomeFactsDailyMeanAndTie verifies zero days, occurrence durations and local peak ties.
func TestHomeFactsDailyMeanAndTie(t *testing.T) {
	s := pageStore(t)
	if err := s.Exec(`DELETE FROM listens;
 INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES
 (1,1,1704066300,60),(1,1,1704067200,120),(1,1,1704153600,180),
 (2,1,1704067200,900);`); err != nil {
		t.Fatal(err)
	}
	loc := time.FixedZone("UTC+0545", 5*3600+45*60)
	from := time.Unix(1703980800, 0).In(loc)
	tf := db.Timeframe{From: from, To: from.Add(4*24*time.Hour - time.Second), Timezone: loc, Resolved: true}
	got, count, err := readHomeKPIs(db.WithProfile(context.Background(), 1), s, tf)
	if err != nil {
		t.Fatal(err)
	}
	// Explicit ranges preserve the shared complete-24-hour-day denominator (3).
	if count != 3 || got[0].Value != 6 || got[1].Average != 1 || got[2].Value != 2 || got[2].Date.Format("2006-01-02") != "2024-01-01" {
		t.Fatalf("facts: %+v count=%d", got, count)
	}
	if !got[0].Compare || got[0].Previous != 0 || got[0].Direction != "" {
		t.Fatalf("empty baseline: %+v", got[0])
	}
	// Equal daily peaks choose the first local date deterministically.
	if err := s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,duration_played) VALUES(1,1,1704153601,0)`); err != nil {
		t.Fatal(err)
	}
	got, _, err = readHomeKPIs(db.WithProfile(context.Background(), 1), s, tf)
	if err != nil || got[2].Value != 2 || got[2].Date.Format("2006-01-02") != "2024-01-01" {
		t.Fatalf("tied peak: %+v %v", got, err)
	}
}
