package webui

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

type ActivityCell struct {
	Date    time.Time
	Count   int64
	Opacity string
	Future  bool
	Week    int
}

type ActivityGrid struct {
	Cells     []ActivityCell
	DayLabels []string
	Streak    int
	Timezone  string
}

type activityReader interface {
	GetListenActivity(context.Context, db.ListenActivityOpts) ([]db.ListenActivityItem, error)
}

// readActivity is shared by Home and media. Only the selected entity's filter
// is supplied by the caller; dates and intensity are presentation concerns.
func readActivity(ctx context.Context, store activityReader, opts db.ListenActivityOpts, weekStart int, now time.Time) (*ActivityGrid, error) {
	opts.Step, opts.Range, opts.Month, opts.Year = db.StepDay, 36*7, 0, 0
	// The database reads and graph share the same clock across calendar boundaries.
	opts.Now = now
	if opts.Timezone == nil {
		opts.Timezone = time.UTC
	}
	items, err := store.GetListenActivity(ctx, opts)
	if err != nil {
		return nil, err
	}
	// ISSUE-334: the streak is derived from the same daily items as the grid, so it never disagrees with it.
	return buildActivity(items, opts.Timezone, weekStart, now)
}

// buildActivity iterates civil dates without normalizing skipped midnights to the previous day.
func buildActivity(items []db.ListenActivityItem, loc *time.Location, weekStart int, now time.Time) (*ActivityGrid, error) {
	if loc == nil || weekStart < 0 || weekStart > 6 {
		return nil, fmt.Errorf("invalid activity presentation options")
	}
	counts := map[string]int64{}
	for _, item := range items {
		if item.Listens < 0 {
			return nil, fmt.Errorf("negative activity count")
		}
		key := item.Start.In(loc).Format("2006-01-02")
		if item.Listens > math.MaxInt64-counts[key] {
			return nil, fmt.Errorf("activity count overflow")
		}
		counts[key] += item.Listens
	}
	grid := &ActivityGrid{Timezone: loc.String()}
	now = now.In(loc)
	today := db.CivilDayKey(now)
	offset := (int(today.Weekday()) - weekStart + 7) % 7
	start := today.AddDate(0, 0, -offset-35*7)
	run := 0
	// ISSUE-367: the intensity ceiling is relative to the profile, taken from the days shown.
	ceiling := activityCeiling(counts, start, today)
	for i := 0; i < 252; i++ {
		civil := start.AddDate(0, 0, i)
		date := db.CivilDayStart(time.Date(civil.Year(), civil.Month(), civil.Day(), 12, 0, 0, 0, loc))
		count := counts[civil.Format("2006-01-02")]
		future := civil.After(today)
		if future {
			count = 0
		}
		opacity := activityOpacity(count, ceiling)
		grid.Cells = append(grid.Cells, ActivityCell{date, count, fmt.Sprintf("%.3f", opacity), future, i / 7})
		// ISSUE-334: Streak is the longest run of consecutive listening days inside the grid window,
		// not the current streak, so a quiet yesterday no longer shows zero.
		if count > 0 {
			run++
			grid.Streak = max(grid.Streak, run)
		} else {
			run = 0
		}
	}
	names := []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	for i := 0; i < 7; i++ {
		label := ""
		if i%2 == 0 {
			label = names[(i+weekStart)%7]
		}
		grid.DayLabels = append(grid.DayLabels, label)
	}
	return grid, nil
}

// Square-root intensity scale (ISSUE-367): a ceiling at the 95th percentile of the
// listening days keeps small profiles visible and stops one marathon day from fading
// every other; the floor avoids painting single-play days as the maximum.
const (
	activityPercentile   = 0.95
	activityCeilingFloor = 4
	activityMinOpacity   = 0.18
)

// activityCeiling is the 95th percentile of the positive daily counts in the window
// [start, today], never below activityCeilingFloor.
func activityCeiling(counts map[string]int64, start, today time.Time) int64 {
	positive := []int64{}
	for day := start; !day.After(today); day = day.AddDate(0, 0, 1) {
		if count := counts[day.Format("2006-01-02")]; count > 0 {
			positive = append(positive, count)
		}
	}
	if len(positive) == 0 {
		return activityCeilingFloor
	}
	slices.Sort(positive)
	return max(positive[min(len(positive)-1, int(float64(len(positive))*activityPercentile))], activityCeilingFloor)
}

// activityOpacity maps a daily count to 0.18..1 by sqrt(count/ceiling), capped at 1.
func activityOpacity(count, ceiling int64) float64 {
	if count <= 0 {
		return activityMinOpacity
	}
	return activityMinOpacity + (1-activityMinOpacity)*min(1, math.Sqrt(float64(count)/float64(ceiling)))
}
