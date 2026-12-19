package webui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// FingerprintMeasure retains an explicit unavailable state instead of inventing zero percentages.
type FingerprintMeasure struct {
	Key       string
	Value     float32
	Available bool
	X, Y      float64
}
type ListeningFingerprint struct {
	// Compare and Reference are set only by Home; Rewind retains the original presentation.
	Compare   bool
	Reference *ListeningFingerprint
	Measures  []FingerprintMeasure
	Points    string
	Complete  bool
	Plays     int64
}

// buildListeningFingerprint counts elapsed civil dates and only their activity, preserving the other period measures.
func buildListeningFingerprint(a db.ListeningFingerprint, tf db.Timeframe, now time.Time) *ListeningFingerprint {
	return deriveListeningFingerprint(a, tf, now, false)
}

// deriveListeningFingerprint lets Home include one civil day while Rewind keeps its original contract.
func deriveListeningFingerprint(a db.ListeningFingerprint, tf db.Timeframe, now time.Time, singleDay bool) *ListeningFingerprint {
	if a.Plays == 0 {
		return nil
	}
	loc := tf.Timezone
	if loc == nil {
		loc = time.UTC
	}
	from, to := db.TimeframeToTimeRangeAt(tf, now)
	if to.After(now) {
		to = now
	}
	start := db.CivilDayKey(db.DatedListenFrom(from).In(loc))
	if tf.AllTime() && a.FirstDated > 0 {
		start = db.CivilDayKey(time.Unix(a.FirstDated, 0).In(loc))
	} else if tf.Period != db.PeriodAllTime && tf.Period != "" && tf.Year == 0 && tf.Month == 0 && tf.Week == 0 && tf.FromUnix == 0 {
		// Rolling windows exclude the initial partial civil date; calendar and explicit ranges include their start.
		start = maxCivilDate(start, db.CivilDayKey(from.In(loc)).AddDate(0, 0, 1))
	}
	end := db.CivilDayKey(to.In(loc))
	days := (end.Unix()-start.Unix())/86400 + 1
	if days <= 0 || (days == 1 && !singleDay) {
		return nil
	}
	active := 0
	for _, day := range a.ActiveDates {
		if !day.Before(start) && !day.After(end) {
			active++
		}
	}
	percent := func(n, d float64) float32 { return float32(math.Max(0, math.Min(100, 100*n/d))) }
	f := &ListeningFingerprint{Complete: true, Plays: a.Plays, Measures: []FingerprintMeasure{
		{Key: "consistency", Value: percent(float64(active), float64(days)), Available: true},
		{Key: "discovery", Available: a.Artists > 0},
		{Key: "repetition", Value: percent(float64(a.Plays-a.Recordings), float64(a.Plays)), Available: true},
		{Key: "variation", Value: percent(1-a.RecordingSquares/float64(a.Plays)/float64(a.Plays), 1), Available: true},
		{Key: "concentration", Available: a.ArtistCredits > 0},
	}}
	if a.Artists > 0 {
		f.Measures[1].Value = percent(float64(a.NewArtists), float64(a.Artists))
	}
	if a.ArtistCredits > 0 {
		f.Measures[4].Value = percent(float64(a.TopArtistCredits), float64(a.ArtistCredits))
	}
	return positionFingerprint(f)
}

// positionFingerprint uses identical coordinates for personal and reference measures.
func positionFingerprint(f *ListeningFingerprint) *ListeningFingerprint {
	var points []string
	for i := range f.Measures {
		m := &f.Measures[i]
		angle := -math.Pi/2 + float64(i)*2*math.Pi/5
		m.X, m.Y = 160+115*math.Cos(angle), 145+115*math.Sin(angle)
		radius := 90 * float64(m.Value) / 100
		points = append(points, fmt.Sprintf("%.2f,%.2f", 160+radius*math.Cos(angle), 145+radius*math.Sin(angle)))
		f.Complete = f.Complete && m.Available
	}
	f.Points = strings.Join(points, " ")
	return f
}

// maxCivilDate preserves the dated-listen cutoff when a rolling start predates reliable history.
func maxCivilDate(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
