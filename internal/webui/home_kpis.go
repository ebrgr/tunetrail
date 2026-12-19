package webui

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
)

type HomeKPI struct {
	Key, Label               string
	Value, Previous          int64
	Average, PreviousAverage float32
	Date                     time.Time
	Compare                  bool
	Change, Direction        string
	Bars                     *HomeBars
}

func homeValues(ctx context.Context, s listening.StatsStore, tf db.Timeframe, charts bool) ([3]float64, time.Time, int64, []*HomeBars, error) {
	// Keep the existing daily average and peak while sharing a bounded chart aggregate.
	items, err := s.GetListenActivity(ctx, db.ListenActivityOpts{Timeframe: &tf, Timezone: tf.Timezone, Step: db.StepDay})
	if err != nil {
		return [3]float64{}, time.Time{}, 0, nil, fmt.Errorf("home daily activity: %w", err)
	}
	return homeValuesFromActivity(ctx, s, tf, charts, items)
}

// homeValuesFromActivity reuses the daily series needed by the period charts and metadata.
func homeValuesFromActivity(ctx context.Context, s listening.StatsStore, tf db.Timeframe, charts bool, items []db.ListenActivityItem) ([3]float64, time.Time, int64, []*HomeBars, error) {
	var values [3]float64
	var peak time.Time
	var err error
	var count int64
	for _, item := range items {
		count += item.Listens
		if float64(item.Listens) > values[2] {
			values[2], peak = float64(item.Listens), item.Start
		}
	}
	// Preserve the accepted average divisor for both rolling and all-time ranges.
	unresolved := tf
	unresolved.Resolved = false
	unresolved.Period = db.PeriodAllTime
	var first int64
	if len(items) > 0 {
		first = items[0].Start.Unix()
	}
	_, days, err := db.ResolveDayCount(unresolved, tf.To, first, len(items) > 0)
	if err != nil {
		return values, peak, 0, nil, fmt.Errorf("home average: %w", err)
	}
	var seconds int64
	var bars []*HomeBars
	if charts {
		var firstDate time.Time
		if len(items) > 0 {
			firstDate = items[0].Start
		}
		intervals, partial := homeIntervals(tf, firstDate)
		var distribution []db.ListenDistribution
		if len(intervals) > 0 {
			distribution, err = s.GetListenDistribution(ctx, intervals)
			if err != nil {
				return values, peak, 0, nil, fmt.Errorf("home distribution: %w", err)
			}
		}
		for _, item := range distribution {
			seconds += item.Seconds
		}
		bars = []*HomeBars{buildHomeBars(intervals, partial, distribution, true), buildHomeBars(intervals, partial, distribution, false)}
		// Presentation metadata never triggers another distribution read.
		unit, years := "day", 0
		if len(intervals) > 0 {
			unit, years = homeIntervalUnit(tf.Period, intervals[0].From, intervals[len(intervals)-1].To)
		}
		for _, graph := range bars {
			graph.Strip = tf.From.IsZero() || tf.Period == db.PeriodAllTime
			graph.Unit, graph.Years = unit, years
		}
	} else {
		seconds, err = s.CountTimeListened(ctx, tf)
		if err != nil {
			return values, peak, 0, nil, fmt.Errorf("home listening time: %w", err)
		}
	}
	values[0], values[1] = float64(seconds)/60, float64(count)/float64(days)
	return values, peak, count, bars, nil
}

// readHomeKPIs retains the standalone KPI entry point for period characterization.
func readHomeKPIs(ctx context.Context, s listening.StatsStore, tf db.Timeframe) ([]HomeKPI, int64, error) {
	return readHomeKPIsWithActivity(ctx, s, tf, nil, nil, true)
}

// readHomeKPIsWithActivity allows Home to suppress every exclusive previous-period read.
func readHomeKPIsWithActivity(ctx context.Context, s listening.StatsStore, tf db.Timeframe, items, priorItems []db.ListenActivityItem, comparison bool) ([]HomeKPI, int64, error) {
	if items == nil {
		var err error
		items, err = s.GetListenActivity(ctx, db.ListenActivityOpts{Timeframe: &tf, Timezone: tf.Timezone, Step: db.StepDay})
		if err != nil {
			return nil, 0, fmt.Errorf("home daily activity: %w", err)
		}
	}
	current, date, count, bars, err := homeValuesFromActivity(ctx, s, tf, true, items)
	if err != nil {
		return nil, 0, err
	}
	var previous [3]float64
	cmp, compare := db.ComparisonRanges(tf, tf.To)
	// Explicit intervals retain the KPI helper's established adjacent-window contract.
	if !compare && tf.Period == "" && !tf.From.IsZero() {
		prior := tf
		prior.To = tf.From.Add(-time.Second)
		prior.From = prior.To.Add(-tf.To.Sub(tf.From))
		cmp.Previous, compare = prior, true
	}
	compare = compare && comparison
	if compare {
		if priorItems == nil {
			priorItems, err = s.GetListenActivity(ctx, db.ListenActivityOpts{Timeframe: &cmp.Previous, Timezone: tf.Timezone, Step: db.StepDay})
			if err != nil {
				return nil, 0, fmt.Errorf("home previous activity: %w", err)
			}
		}
		previous, _, _, _, err = homeValuesFromActivity(ctx, s, cmp.Previous, false, priorItems)
		if err != nil {
			return nil, 0, err
		}
	}
	result := make([]HomeKPI, 3)
	for i, metric := range []struct{ key, label string }{
		{"minutes", "Listening time (minutes)"},
		{"average", "Average plays / day"},
		{"peak", "Plays on most active day"},
	} {
		key := metric.key
		k := HomeKPI{Key: key, Label: metric.label, Value: int64(current[i]), Previous: int64(previous[i]), Compare: compare}
		if i < len(bars) {
			k.Bars = bars[i]
		}
		if key == "average" {
			k.Average, k.PreviousAverage = float32(current[i]), float32(previous[i])
		}
		if key == "peak" {
			k.Date = date
		}
		if compare {
			k.Direction = "same"
			if previous[i] == 0 && current[i] > 0 {
				// An empty baseline has an absolute value but no defined percentage.
				k.Direction = ""
			} else if previous[i] != 0 {
				delta := 100 * (current[i] - previous[i]) / previous[i]
				if math.Round(math.Abs(delta)) != 0 {
					k.Change = fmt.Sprintf("%.0f", math.Abs(delta))
					k.Direction = "more"
					if delta < 0 {
						k.Direction = "less"
					}
				}
			}
		}
		result[i] = k
	}
	return result, count, nil
}
