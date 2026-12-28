package webui

import (
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// HomePeriodFacts contains facts for the selected listening period.
type HomePeriodFacts struct {
	Title                              string
	Night                              float32
	Weeks, Streak, NewArtists, Artists int
	ShowWeeks, ShowStreak, ShowArtists bool
}

// buildHomePeriodFacts derives night hours, ISO weeks and clipped civil streaks without SQL.
func buildHomePeriodFacts(a db.ListeningFingerprint, period db.Period) *HomePeriodFacts {
	if a.Plays == 0 {
		return nil
	}
	f := &HomePeriodFacts{Title: "home.facts." + string(period), NewArtists: a.NewArtists, Artists: a.Artists, ShowArtists: period != db.PeriodAllTime, ShowWeeks: period == db.PeriodMonth || period == db.PeriodYear || period == db.PeriodAllTime, ShowStreak: period != db.PeriodDay && period != db.PeriodAllTime}
	var night int64
	for hour, n := range a.Hours {
		if hour >= 18 || hour < 6 {
			night += n
		}
	}
	f.Night = 100 * float32(night) / float32(a.Plays)
	weeks := map[[2]int]bool{}
	streak := 0
	var previous time.Time
	for _, day := range a.ActiveDates {
		year, week := day.ISOWeek()
		weeks[[2]int{year, week}] = true
		if !previous.IsZero() && day.Equal(previous.AddDate(0, 0, 1)) {
			streak++
		} else {
			streak = 1
		}
		if streak > f.Streak {
			f.Streak = streak
		}
		previous = day
	}
	f.Weeks = len(weeks)
	return f
}
