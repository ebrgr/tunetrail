package db

import (
	"fmt"
	"time"
)

type Timeframe struct {
	Period   Period
	Year     int
	Month    int
	Week     int
	FromUnix int64
	ToUnix   int64
	From     time.Time
	To       time.Time
	Timezone *time.Location
	// Resolved preserves both exact bounds, including a zero start for all_time.
	Resolved bool
}

func TimeframeToTimeRange(tf Timeframe) (t1, t2 time.Time) {
	return TimeframeToTimeRangeAt(tf, time.Now())
}

// TimeframeToTimeRangeAt resolves a timeframe against one captured clock value.
func TimeframeToTimeRangeAt(tf Timeframe, now time.Time) (t1, t2 time.Time) {
	if tf.Resolved {
		return tf.From, tf.To
	}
	loc := tf.Timezone
	if loc == nil {
		loc, _ = time.LoadLocation("UTC")
	}
	// Infer omitted calendar fields using the requested zone; rolling periods keep their existing clock.
	calendarNow := now.In(loc)

	// ---------------------------------------------------------------------
	// 1. Explicit From / To (time.Time) — highest precedence
	// ---------------------------------------------------------------------
	if !tf.From.IsZero() {
		if tf.To.IsZero() {
			return tf.From, now
		}
		return tf.From, tf.To
	}

	// ---------------------------------------------------------------------
	// 2. Unix timestamps
	// ---------------------------------------------------------------------
	if tf.FromUnix != 0 {
		t1 = time.Unix(tf.FromUnix, 0).In(loc)
		if tf.ToUnix == 0 {
			return t1, now
		}
		t2 = time.Unix(tf.ToUnix, 0).In(loc)
		return t1, t2
	}

	// ---------------------------------------------------------------------
	// 3. Derived ranges (Year / Month / Week)
	// ---------------------------------------------------------------------

	// YEAR only
	if tf.Year != 0 && tf.Month == 0 && tf.Week == 0 {
		start := CivilDayStart(time.Date(tf.Year, 1, 1, 12, 0, 0, 0, loc))
		end := CivilDayStart(time.Date(tf.Year+1, 1, 1, 12, 0, 0, 0, loc)).Add(-time.Second)
		return start, end
	}

	// MONTH (+ optional year)
	if tf.Month != 0 {
		year := tf.Year
		if year == 0 {
			year = calendarNow.Year()
			if int(calendarNow.Month()) < tf.Month {
				year--
			}
		}

		start := CivilDayStart(time.Date(year, time.Month(tf.Month), 1, 12, 0, 0, 0, loc))
		end := endOfMonth(year, time.Month(tf.Month), loc)
		return start, end
	}

	// WEEK (+ optional year)
	if tf.Week != 0 {
		year := tf.Year
		if year == 0 {
			var currentWeek int
			year, currentWeek = calendarNow.ISOWeek()
			if currentWeek < tf.Week {
				year--
			}
		}

		// ISO week 1 contains Jan 4
		jan4 := time.Date(year, 1, 4, 12, 0, 0, 0, loc)
		week1Start := startOfWeek(jan4)

		start := CivilDayStart(time.Date(week1Start.Year(), week1Start.Month(), week1Start.Day()+(tf.Week-1)*7, 12, 0, 0, 0, loc))
		end := endOfWeek(start)
		return start, end
	}

	// ---------------------------------------------------------------------
	// 4. Period
	// ---------------------------------------------------------------------

	if !tf.Period.IsZero() {
		return StartTimeFromPeriodAt(tf.Period, now), now
	}

	// ---------------------------------------------------------------------
	// 5. Fallback: empty timeframe → zero values
	// ---------------------------------------------------------------------
	return time.Time{}, time.Time{}
}

func startOfWeek(t time.Time) time.Time {
	// Resolve the first existing instant on the ISO Monday.
	// ISO week: Monday = 1
	weekday := int(t.Weekday())
	if weekday == 0 { // Sunday
		weekday = 7
	}
	return CivilDayStart(time.Date(t.Year(), t.Month(), t.Day()-weekday+1, 12, 0, 0, 0, t.Location()))
}
func endOfWeek(t time.Time) time.Time {
	// The next week's local boundary is not always 168 elapsed hours away.
	monday := startOfWeek(t)
	return CivilDayStart(time.Date(monday.Year(), monday.Month(), monday.Day()+7, 12, 0, 0, 0, monday.Location())).Add(-time.Second)
}
func endOfMonth(year int, month time.Month, loc *time.Location) time.Time {
	// Use the first real instant of the next month, even if midnight is skipped.
	startNextMonth := CivilDayStart(time.Date(year, month+1, 1, 12, 0, 0, 0, loc))
	return startNextMonth.Add(-time.Second)
}

// CalendarPeriod reports whether the timeframe selects a calendar year, month
// or ISO week instead of an explicit or rolling range.
func (tf Timeframe) CalendarPeriod() bool {
	return tf.From.IsZero() && tf.FromUnix == 0 && (tf.Year != 0 || tf.Month != 0 || tf.Week != 0)
}

// AllTime reports whether the timeframe selects the whole history.
func (tf Timeframe) AllTime() bool {
	return tf.From.IsZero() && tf.FromUnix == 0 && tf.Year == 0 && tf.Month == 0 && tf.Week == 0 && tf.Period == PeriodAllTime
}

// ResolveDayCount freezes an unresolved timeframe against one clock and returns
// the resolved timeframe together with the number of days that daily averages
// divide by (ISSUE-176). Calendar periods count civil dates, including dates
// with zero listens; an in-progress calendar period ends at the query instant
// and counts today in the denominator. Rolling and explicit ranges keep their
// complete elapsed 24-hour periods, and all-time spans the first listen to now.
// firstUnix is the profile's first listen; hasFirst says whether one exists.
func ResolveDayCount(tf Timeframe, now time.Time, firstUnix int64, hasFirst bool) (Timeframe, int64, error) {
	if tf.Resolved {
		return tf, 0, fmt.Errorf("timeframe already resolved")
	}
	calendar := tf.CalendarPeriod()
	allTime := tf.AllTime()
	from, to := TimeframeToTimeRangeAt(tf, now)
	if to.Before(from) {
		return tf, 0, fmt.Errorf("interval ends before it starts")
	}
	loc := tf.Timezone
	if loc == nil {
		loc = time.UTC
	}
	tf.From, tf.To, tf.Resolved = from, to, true
	if from.IsZero() && to.IsZero() {
		return tf, 1, nil
	}
	// A calendar period that contains the query instant is still running: limit
	// its events to now and count today in the denominator.
	if calendar && !now.Before(from) && !now.After(to) {
		tf.To = now
		days, err := civilDays(from, now, loc)
		return tf, days, err
	}
	if allTime {
		if !hasFirst {
			return tf, 1, nil
		}
		firstTime := time.Unix(firstUnix, 0)
		if firstTime.After(to) {
			return tf, 1, nil
		}
		if firstTime.Before(from) {
			firstTime = from
		}
		days, err := civilDays(firstTime, to, loc)
		return tf, days, err
	}
	if calendar {
		return tf, calendarDays(tf, now), nil
	}
	// Unsigned subtraction is exact for ordered int64 Unix seconds, even when
	// the duration exceeds time.Duration's approximately 290-year range.
	seconds := uint64(to.Unix()) - uint64(from.Unix()) //nolint:gosec // modular subtraction is exact for ordered times
	days := int64(seconds / 86400)                     //nolint:gosec // the quotient always fits in int64
	if days < 1 {
		days = 1
	}
	return tf, days, nil
}

func calendarDays(tf Timeframe, now time.Time) int64 {
	// Infer an omitted calendar year in the same zone used to resolve the range.
	if tf.Timezone != nil {
		now = now.In(tf.Timezone)
	} else {
		now = now.UTC()
	}
	if tf.Month != 0 {
		year := tf.Year
		if year == 0 {
			year = now.Year()
			if int(now.Month()) < tf.Month {
				year--
			}
		}
		month := time.Date(year, time.Month(tf.Month), 1, 12, 0, 0, 0, time.UTC)
		return int64(time.Date(month.Year(), month.Month()+1, 0, 12, 0, 0, 0, time.UTC).Day())
	}
	if tf.Week != 0 {
		return 7
	}
	year := tf.Year
	if year%400 == 0 || year%4 == 0 && year%100 != 0 {
		return 366
	}
	return 365
}

func civilDays(from, to time.Time, loc *time.Location) (int64, error) {
	a, b := from.In(loc), to.In(loc)
	if a.Year() < 0 || a.Year() > 10000 || b.Year() < 0 || b.Year() > 10000 {
		return 0, fmt.Errorf("calendar date outside supported years")
	}
	aDay := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC).Unix()
	bDay := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC).Unix()
	days := (bDay-aDay)/86400 + 1
	if days < 1 {
		return 0, fmt.Errorf("interval contains no calendar days")
	}
	return days, nil
}
