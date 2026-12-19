package webui

import (
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/i18n"
)

type HomeBar struct {
	From, To       time.Time
	Count, Seconds int64
	Minutes        float32
	Share          float64
	Y, Height      string
	Partial        bool
	Level          int
	Peak           bool
}

type HomeBars struct {
	Rows                     []HomeBar
	Minutes                  bool
	Empty                    bool
	Strip                    bool
	Unit                     string
	Years                    int
	Peak                     *HomeBar
	Ties                     int
	TotalCount, TotalSeconds int64
	End                      time.Time
	TotalMinutes             float32
}

// homeIntervals clips civil boundaries to the selected rolling interval.
func homeIntervals(tf db.Timeframe, first time.Time) ([]db.ListenInterval, []bool) {
	loc := tf.Timezone
	if loc == nil {
		loc = time.UTC
	}
	from, end := tf.From.In(loc), tf.To.In(loc).Add(time.Second)
	period := tf.Period
	if tf.From.IsZero() {
		from, period = first.In(loc), db.PeriodAllTime
		if first.IsZero() {
			return nil, nil
		}
	}
	// Explicit ranges used by callers keep the same presentation granularity.
	if period.IsZero() {
		switch elapsed := end.Sub(from); {
		case elapsed <= 25*time.Hour+time.Second:
			period = db.PeriodDay
		case elapsed <= 32*24*time.Hour:
			period = db.PeriodMonth
		default:
			period = db.PeriodYear
		}
	}
	unit, stepYears := homeIntervalUnit(period, from, end)
	var intervals []db.ListenInterval
	var partial []bool
	for start := from; start.Before(end); {
		var base, next time.Time
		switch {
		case period == db.PeriodDay:
			base, next = start, start.Add(time.Hour)
		case unit == "month" || unit == "quarter":
			base = db.CivilDayStart(time.Date(start.Year(), start.Month(), 1, 12, 0, 0, 0, loc))
			months := 1
			if unit == "quarter" {
				months = 3
				base = db.CivilDayStart(time.Date(start.Year(), time.Month((int(start.Month())-1)/3*3+1), 1, 12, 0, 0, 0, loc))
			}
			next = db.CivilDayStart(time.Date(base.Year(), base.Month()+time.Month(months), 1, 12, 0, 0, 0, loc))
		case stepYears > 0:
			base = db.CivilDayStart(time.Date(start.Year(), 1, 1, 12, 0, 0, 0, loc))
			next = db.CivilDayStart(time.Date(start.Year()+stepYears, 1, 1, 12, 0, 0, 0, loc))
		case unit == "week":
			base = db.CivilDayStart(time.Date(start.Year(), start.Month(), start.Day()-(int(start.Weekday())+6)%7, 12, 0, 0, 0, loc))
			next = db.CivilDayStart(time.Date(base.Year(), base.Month(), base.Day()+7, 12, 0, 0, 0, loc))
		default:
			base = db.CivilDayStart(start)
			next = db.CivilDayStart(time.Date(start.Year(), start.Month(), start.Day()+1, 12, 0, 0, 0, loc))
		}
		clipped := next.After(end)
		if clipped {
			next = end
		}
		intervals = append(intervals, db.ListenInterval{From: start, To: next})
		partial = append(partial, start.After(base) || clipped)
		start = next
	}
	return intervals, partial
}

// buildHomeBars keeps exact seconds outside SVG and gives zero buckets no height.
func buildHomeBars(intervals []db.ListenInterval, partial []bool, items []db.ListenDistribution, minutes bool) *HomeBars {
	g := &HomeBars{Minutes: minutes, Empty: true}
	var peak int64
	for _, item := range items {
		value := item.Listens
		if minutes {
			value = item.Seconds
		}
		peak = max(peak, value)
	}
	for _, item := range items {
		if item.Listens > 0 {
			g.Empty = false
		}
	}
	for i, item := range items {
		value := item.Listens
		if minutes {
			value = item.Seconds
		}
		height := 0.0
		if peak > 0 {
			height = 32 * float64(value) / float64(peak)
		}
		level := 0
		if value > 0 {
			// Integer thresholds preserve exact boundaries without multiplying large totals.
			for band := int64(1); band <= 5; band++ {
				if value <= peak/5*band+peak%5*band/5 {
					level = 6 - int(band)
					break
				}
			}
		}
		g.TotalCount += item.Listens
		g.TotalSeconds += item.Seconds
		g.Rows = append(g.Rows, HomeBar{
			Level: level,
			From:  intervals[i].From, To: intervals[i].To.Add(-time.Second),
			Count: item.Listens, Seconds: item.Seconds, Minutes: float32(item.Seconds) / 60,
			Y: fmt.Sprintf("%.3f", 32-height), Height: fmt.Sprintf("%.3f", height), Partial: partial[i],
		})
	}
	if len(g.Rows) > 0 {
		g.End = g.Rows[len(g.Rows)-1].To
	}
	g.TotalMinutes = float32(g.TotalSeconds) / 60
	// Normalize shares once; flex growth fills the strip without rounding gaps.
	total := g.TotalCount
	if minutes {
		total = g.TotalSeconds
	}
	if total > 0 {
		for i := range g.Rows {
			value := g.Rows[i].Count
			if minutes {
				value = g.Rows[i].Seconds
			}
			g.Rows[i].Share = 100 * float64(value) / float64(total)
		}
	}
	// Select the numeric maximum before formatting minutes; the first tie wins.
	for i := range g.Rows {
		row := &g.Rows[i]
		value := row.Count
		if minutes {
			value = row.Seconds
		}
		if peak > 0 && value == peak {
			g.Ties++
			if g.Peak == nil {
				g.Peak = row
				// Mark only the first numeric peak, independently of its intensity band.
				row.Peak = true
			}
		}
	}
	return g
}

// homeIntervalUnit counts actual civil buckets, including both partial extremes.
func homeIntervalUnit(period db.Period, from, end time.Time) (string, int) {
	if period == db.PeriodDay {
		return "hour", 0
	}
	if period == db.PeriodYear {
		return "month", 0
	}
	if period != db.PeriodAllTime {
		return "day", 0
	}
	last := end.Add(-time.Second)
	civil := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	days := int(civil(last).Sub(civil(from)).Hours()/24) + 1
	if days <= 31 {
		return "day", 0
	}
	monday := civil(from).AddDate(0, 0, -(int(from.Weekday())+6)%7)
	if int(civil(last).Sub(monday).Hours()/24)/7+1 <= 24 {
		return "week", 0
	}
	months := (last.Year()-from.Year())*12 + int(last.Month()-from.Month()) + 1
	if months <= 24 {
		return "month", 0
	}
	quarters := (last.Year()-from.Year())*4 + (int(last.Month())-1)/3 - (int(from.Month())-1)/3 + 1
	if quarters <= 24 {
		return "quarter", 0
	}
	return "year", (last.Year() - from.Year() + 24) / 24
}

// homeIntervalLabel names the actual clipped bucket without introducing future dates.
func homeIntervalLabel(locale *i18n.View, from, to time.Time, unit string) string {
	shortDate := func(t time.Time) string { return fmt.Sprintf("%.5s", locale.Date(t)) }
	switch unit {
	case "week":
		if from.Year() != to.Year() {
			return locale.Date(from) + "–" + locale.Date(to)
		}
		if from.YearDay() == to.YearDay() {
			return shortDate(from)
		}
		if from.Month() == to.Month() {
			if locale != nil && locale.Tag == "pt-BR" {
				return from.Format("02") + "–" + shortDate(to)
			}
			return shortDate(from) + "–" + to.Format("02")
		}
		return shortDate(from) + "–" + shortDate(to)
	case "month":
		return fmt.Sprintf("%s/%d", locale.Month(from.Month(), true), from.Year())
	case "quarter":
		quarter := (int(from.Month())-1)/3 + 1
		if locale != nil {
			return locale.Format("home.bars.quarter_label", map[string]any{"Quarter": quarter, "Year": from.Year()}, nil)
		}
		return fmt.Sprintf("Q%d/%d", quarter, from.Year())
	case "year":
		if from.Year() != to.Year() {
			return fmt.Sprintf("%d–%d", from.Year(), to.Year())
		}
		return fmt.Sprint(from.Year())
	default:
		return shortDate(from)
	}
}
