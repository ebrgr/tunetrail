package webui

import (
	"context"
	"encoding/xml"
	"errors"
	"html"
	"math"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

func TestActivityCalendarTimezoneWeekStartAndThresholds(t *testing.T) {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 4, 1, 0, 0, 0, time.UTC) // Tuesday evening in Sao Paulo.
	items := []db.ListenActivityItem{{Start: now, Listens: 2}, {Start: now.Add(-time.Hour), Listens: 8}}
	// ISSUE-367: the only listening day is its own ceiling, so it gets full intensity.
	for _, tc := range []struct{ opacity string }{{"1.000"}} {
		grid, err := buildActivity(items, loc, 1, now)
		if err != nil || len(grid.Cells) != 252 || grid.Streak != 1 || grid.DayLabels[0] != "Mon" {
			t.Fatalf("grid: %v", err)
		}
		cell := grid.Cells[246]
		if cell.Date.Format("2006-01-02") != "2026-11-03" || cell.Count != 10 || cell.Opacity != tc.opacity {
			t.Fatalf("timezone/intensity: %+v", cell)
		}
		futures := 0
		for _, cell := range grid.Cells {
			if cell.Future {
				futures++
				if cell.Count != 0 {
					t.Fatal("future cell has activity")
				}
			}
		}
		if futures != 5 {
			t.Fatalf("future days: %d", futures)
		}
		if grid.Cells[69].Week != 9 || grid.Cells[70].Week != 10 {
			t.Fatal("mobile ten-week cut lost")
		}
	}
	for start := 0; start < 7; start++ {
		grid, err := buildActivity(nil, loc, start, now)
		if err != nil || int(grid.Cells[0].Date.Weekday()) != start {
			t.Fatal("week-start alignment")
		}
	}
}

func TestActivityUsesCalendarDaysAcrossDSTAndRejectsInvalidCounts(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 9, 12, 0, 0, 0, time.UTC)
	grid, err := buildActivity(nil, loc, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	short, long := false, false
	for i, c := range grid.Cells {
		key := c.Date.Format("2006-01-02")
		if seen[key] || c.Date.Hour() != 0 {
			t.Fatal("duplicate or shifted calendar day")
		}
		seen[key] = true
		if i > 0 {
			hours := c.Date.Sub(grid.Cells[i-1].Date).Hours()
			short = short || hours == 23
			long = long || hours == 25
		}
	}
	if !short || !long {
		t.Fatal("DST boundaries were not represented")
	}
	for _, items := range [][]db.ListenActivityItem{{{Start: now, Listens: -1}}, {{Start: now, Listens: math.MaxInt64}, {Start: now, Listens: 1}}} {
		if _, err := buildActivity(items, loc, 1, now); err == nil {
			t.Fatal("invalid count became a valid chart")
		}
	}
}

type activityProbe struct {
	activityOpts db.ListenActivityOpts
}

func (p *activityProbe) GetListenActivity(_ context.Context, o db.ListenActivityOpts) ([]db.ListenActivityItem, error) {
	p.activityOpts = o
	return nil, nil
}

// TestActivityReaderPreservesFilterAndLocalTimezone keeps process timezone semantics.
func TestActivityReaderPreservesFilterAndLocalTimezone(t *testing.T) {
	probe := &activityProbe{}
	grid, err := readActivity(context.Background(), probe, db.ListenActivityOpts{ArtistID: 7, Timezone: time.FixedZone("Local", 0), Year: 1999, Month: 12, Range: 1, Step: db.StepYear}, 0, time.Now())
	if err != nil || grid.Streak != 0 || grid.Timezone != "Local" {
		t.Fatal("activity read contract")
	}
	for _, o := range []db.ListenActivityOpts{probe.activityOpts} {
		if o.ArtistID != 7 || o.AlbumID != 0 || o.TrackID != 0 || o.Timezone.String() != "Local" || o.Step != db.StepDay || o.Range != 252 || o.Year != 0 || o.Month != 0 {
			t.Fatalf("filter/date options: %+v", o)
		}
	}
}

func TestInterestSVGFiniteBoundedCurveAndAccessibleIntervals(t *testing.T) {
	for _, counts := range [][]int64{{}, {0, 0}, {3}, {5, 5, 5, 5}, {0, 100, 0, 100, 0}, {math.MaxInt64, 0}} {
		items := []db.InterestBucket{}
		for i, c := range counts {
			items = append(items, db.InterestBucket{BucketStart: time.Unix(int64(i), 0), BucketEnd: time.Unix(int64(i+1), 0), ListenCount: c})
		}
		graph, err := buildInterest(items, time.UTC, "test-interest")
		if err != nil {
			t.Fatal(err)
		}
		if len(graph.Rows) != len(items) {
			t.Fatal("table lost intervals")
		}
		for _, invalid := range []string{"NaN", "Inf"} {
			if strings.Contains(graph.Line, invalid) || strings.Contains(graph.Area, invalid) {
				t.Fatal("nonfinite SVG")
			}
		}
		if graph.Total == 0 && (!graph.Empty || graph.Line != "") {
			t.Fatal("empty chart fabricated a path")
		}
		if len(counts) > 1 && graph.Total > 0 && !strings.Contains(graph.Line, " C") {
			t.Fatal("bounded curve missing")
		}
		if len(counts) == 1 && graph.Total > 0 && graph.SingleX == "" {
			t.Fatal("single value is invisible")
		}
	}
	bad := []db.InterestBucket{{BucketStart: time.Unix(1, 0), BucketEnd: time.Unix(0, 0), ListenCount: 1}}
	if _, err := buildInterest(bad, time.UTC, "test"); err == nil {
		t.Fatal("reversed interval accepted")
	}
}

type graphProbe struct {
	ReadStore
	activityOpts []db.ListenActivityOpts
	interestOpts []db.GetInterestOpts
}

func (p *graphProbe) GetListenActivity(ctx context.Context, o db.ListenActivityOpts) ([]db.ListenActivityItem, error) {
	p.activityOpts = append(p.activityOpts, o)
	return p.ReadStore.GetListenActivity(ctx, o)
}
func (p *graphProbe) GetInterest(ctx context.Context, o db.GetInterestOpts) ([]db.InterestBucket, error) {
	p.interestOpts = append(p.interestOpts, o)
	return p.ReadStore.GetInterest(ctx, o)
}

func TestHomeAndMediaGraphsUseOnlyTheirOwnFiltersAndCounts(t *testing.T) {
	s := pageStore(t)
	probe := &graphProbe{ReadStore: s}
	h, err := NewHandler(probe, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"home", "artist", "album", "track"} {
		path := "/alpha?tz=UTC"
		if kind != "home" {
			path = "/alpha/" + kind + "/1?tz=UTC"
		}
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Cookie", "tunetrail-weekstart=1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		o := probe.activityOpts[len(probe.activityOpts)-1]
		if o.ArtistID != map[string]int32{"artist": 1}[kind] || o.AlbumID != map[string]int32{"album": 1}[kind] || o.TrackID != map[string]int32{"track": 1}[kind] || o.Timezone != time.UTC {
			t.Fatalf("activity escaped its entity: %+v", o)
		}
		if !strings.Contains(w.Body.String(), "Activity values") || !strings.Contains(w.Body.String(), "<caption>Daily listening activity</caption>") {
			t.Fatal("missing non-JS activity values")
		}
		if kind == "home" {
			if len(probe.interestOpts) != 0 {
				t.Fatal("home gained unrelated interest query")
			}
			continue
		}
		interest := probe.interestOpts[len(probe.interestOpts)-1]
		if interest.Buckets != 16 || interest.ArtistID != o.ArtistID || interest.AlbumID != o.AlbumID || interest.TrackID != o.TrackID {
			t.Fatal("interest escaped its entity")
		}
		text := html.UnescapeString(w.Body.String())
		if strings.Contains(text, "ZgotmplZ") || !strings.Contains(text, "Interest values") || !strings.Contains(text, "(inclusive)") {
			t.Fatal("inaccessible or invalid graph markup")
		}
		start := strings.Index(text, `<svg viewBox="0 0 450 120"`)
		if start < 0 {
			t.Fatal("missing SVG")
		}
		end := strings.Index(text[start:], "</svg>") + start + len("</svg>")
		var svg any
		if err := xml.Unmarshal([]byte(text[start:end]), &svg); err != nil {
			t.Fatalf("invalid SVG XML: %v", err)
		}
	}
	for _, profile := range []struct {
		slug  string
		id    int
		total int64
	}{{"alpha", 1, 2}, {"beta", 2, 1}} {
		p := LivePage{Page: Page{Profile: &Profile{ID: profile.id, Slug: profile.slug}}, Options: db.GetItemsOpts{Timeframe: db.Timeframe{Period: db.PeriodAllTime, Timezone: time.UTC}}, Errors: map[string]bool{}}
		if err := h.loadMedia(db.WithProfile(context.Background(), int32(profile.id)), &p, "track", 1); err != nil {
			t.Fatal(err)
		}
		if p.Media.Interest.Total != profile.total {
			t.Fatal("interest leaked across profiles")
		}
		var activityTotal int64
		for _, c := range p.Activity.Cells {
			activityTotal += c.Count
		}
		if activityTotal != profile.total {
			t.Fatal("activity leaked across profiles")
		}
	}
}

type brokenGraphs struct {
	ReadStore
	streakOnly bool
}

func (s brokenGraphs) GetListenActivity(ctx context.Context, o db.ListenActivityOpts) ([]db.ListenActivityItem, error) {
	if s.streakOnly {
		return s.ReadStore.GetListenActivity(ctx, o)
	}
	return nil, errors.New("private activity SQL")
}
func (s brokenGraphs) GetInterest(context.Context, db.GetInterestOpts) ([]db.InterestBucket, error) {
	return nil, errors.New("private interest SQL")
}
func TestGraphFailuresPreserveHeadersWithoutFakeZeros(t *testing.T) {
	s := pageStore(t)
	for _, streakOnly := range []bool{false} {
		h, err := NewHandler(brokenGraphs{s, streakOnly}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/alpha", "/alpha/artist/1"} {
			w := pageRequest(h, path)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, `data-listen-count="3"`) || !strings.Contains(body, "Activity unavailable") || strings.Contains(body, "private ") || strings.Contains(body, "Activity values") {
				t.Fatal("failed graph became valid data")
			}
			if strings.Contains(path, "artist") && (!strings.Contains(body, "Interest unavailable") || strings.Contains(body, "Interest values")) {
				t.Fatal("interest failure became zeros")
			}
		}
	}
}

// TestInterestStoreAndHTMLParity preserves scoped graph totals after retiring JSON reads.
func TestInterestStoreAndHTMLParity(t *testing.T) {
	s := pageStore(t)
	for _, kind := range []string{"artist", "album", "track"} {
		for _, profile := range []struct {
			slug string
			id   int
		}{{"alpha", 1}, {"beta", 2}} {
			opts := db.GetInterestOpts{Buckets: 16}
			switch kind {
			case "artist":
				opts.ArtistID = 1
			case "album":
				opts.AlbumID = 1
			case "track":
				opts.TrackID = 1
			}
			items, err := s.GetInterest(db.WithProfile(t.Context(), int32(profile.id)), opts)
			if err != nil {
				t.Fatal(err)
			}
			h, err := NewHandler(s, Options{})
			if err != nil {
				t.Fatal(err)
			}
			body := pageRequest(h, "/"+profile.slug+"/"+kind+"/1").Body.String()
			var sum int64
			for _, item := range items {
				sum += item.ListenCount
			}
			unit := " plays in 16 intervals"
			if sum == 1 {
				unit = " play in 16 intervals"
			}
			if !strings.Contains(body, strconv.FormatInt(sum, 10)+unit) {
				t.Fatal("HTML/store interest counts differ")
			}
		}
	}
}

// TestActivityGridUsesCivilDatesWhenMidnightIsSkipped avoids a duplicated previous day.
func TestActivityGridUsesCivilDatesWhenMidnightIsSkipped(t *testing.T) {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2018, 11, 4, 1, 30, 0, 0, loc)
	grid, err := buildActivity([]db.ListenActivityItem{{Start: at, Listens: 3}}, loc, 1, time.Date(2018, 11, 5, 12, 0, 0, 0, loc))
	if err != nil {
		t.Fatal(err)
	}
	matches := 0
	for _, cell := range grid.Cells {
		if cell.Date.Format("2006-01-02") == "2018-11-04" {
			matches++
			if cell.Count != 3 || cell.Date.Hour() != 1 {
				t.Fatalf("bad DST cell: %+v", cell)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("expected one civil date, got %d", matches)
	}
}

// TestActivityStreakIsLongestRunInWindow covers ISSUE-334: an old run still counts when yesterday was quiet.
func TestActivityStreakIsLongestRunInWindow(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	day := func(back int) db.ListenActivityItem {
		return db.ListenActivityItem{Start: now.AddDate(0, 0, -back), Listens: 1}
	}
	for name, tc := range map[string]struct {
		items []db.ListenActivityItem
		want  int
	}{
		"empty window":         {nil, 0},
		"old run, quiet today": {[]db.ListenActivityItem{day(20), day(19), day(18), day(5)}, 3},
		"current run longest":  {[]db.ListenActivityItem{day(30), day(2), day(1), day(0)}, 3},
	} {
		grid, err := buildActivity(tc.items, time.UTC, 0, now)
		if err != nil || grid.Streak != tc.want {
			t.Fatalf("%s: streak %d, want %d (%v)", name, grid.Streak, tc.want, err)
		}
	}
}

// TestActivityScaleIsRelativeToTheProfile covers ISSUE-367: sqrt scale with a p95 ceiling
// and a floor of 4, so small profiles stay visible and marathons do not wash out the rest.
func TestActivityScaleIsRelativeToTheProfile(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	at := func(back int, n int64) db.ListenActivityItem {
		return db.ListenActivityItem{Start: now.AddDate(0, 0, -back), Listens: n}
	}
	opacity := func(items []db.ListenActivityItem, back int) string {
		grid, err := buildActivity(items, time.UTC, 0, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, cell := range grid.Cells {
			if cell.Date.Format("2006-01-02") == now.AddDate(0, 0, -back).Format("2006-01-02") {
				return cell.Opacity
			}
		}
		t.Fatal("day not in grid")
		return ""
	}
	// Small profile: one play per day is below the floor of 4, so it is not painted as the peak.
	if got := opacity([]db.ListenActivityItem{at(1, 1), at(2, 1)}, 1); got != "0.590" {
		t.Fatalf("single play opacity %s", got)
	}
	// Large profile: 20 days of 25 plays and one marathon of 400; the ceiling is 25, not 400.
	items := []db.ListenActivityItem{at(0, 400)}
	for i := 1; i <= 20; i++ {
		items = append(items, at(i, 25))
	}
	if got := opacity(items, 3); got != "1.000" {
		t.Fatalf("typical day opacity %s", got)
	}
	if activityCeiling(map[string]int64{}, now, now) != activityCeilingFloor || activityOpacity(0, 10) != activityMinOpacity {
		t.Fatal("empty ceiling or zero count")
	}
}
