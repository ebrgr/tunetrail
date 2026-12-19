package extras

import (
	"slices"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// Minimums of the genre flow (ISSUE-367): below them the view explains why instead of drawing.
const (
	MinCoverage = 0.30 // share of the dated listens that carry a genre (or a country)
	MinPoints   = 3    // months with genre listens (flow), buckets with listens (phases)
	MaxFamilies = 7    // drawn families before the rest joins Other
)

// Series is one named band of the flow, one value per bucket.
type Series struct {
	Key    string
	Values []float64
	Total  float64
}

// Flow is the genre flow of a period, ready to draw.
type Flow struct {
	Unit     Unit
	Buckets  []Bucket
	Series   []Series // largest first; Other, when present, is last
	Covered  float64  // weighted listens with a genre
	Total    int64    // dated listens of the period
	Points   int      // buckets with at least one covered listen
	Coverage float64  // Covered / Total
}

// Enough reports whether the flow passes the coverage and points minimums.
func (f Flow) Enough() bool {
	return f.Total > 0 && f.Coverage >= MinCoverage && f.Points >= MinPoints && len(f.Series) > 0
}

// GenreFlow groups weighted genre listens into families per civil bucket. The buckets
// start at the first listen when from is unbounded (all time).
func GenreFlow(in *db.GenreListens, from, to time.Time, loc *time.Location) Flow {
	f := Flow{}
	if in == nil {
		return f
	}
	f.Total = in.Total
	if len(in.Rows) == 0 {
		return f
	}
	// All time has no real start: the series begins at the first dated listen.
	if from.IsZero() || from.Unix() <= db.DatedListenStart {
		from = time.Unix(in.Rows[0].ListenedAt, 0)
		for _, row := range in.Rows {
			from = minTime(from, time.Unix(row.ListenedAt, 0))
		}
	}
	f.Unit, f.Buckets = Month, BucketsOf(Month, from, to, loc)
	values := map[string][]float64{}
	used := make([]bool, len(f.Buckets))
	for _, row := range in.Rows {
		i := Index(f.Buckets, time.Unix(row.ListenedAt, 0))
		if i < 0 {
			continue
		}
		family := Family(row.Genre)
		if values[family] == nil {
			values[family] = make([]float64, len(f.Buckets))
		}
		values[family][i] += row.Weight
		f.Covered += row.Weight
		used[i] = true
	}
	for _, u := range used {
		if u {
			f.Points++
		}
	}
	if f.Total > 0 {
		f.Coverage = f.Covered / float64(f.Total)
	}
	f.Series = topSeries(values, MaxFamilies)
	return f
}

// topSeries keeps the largest series and folds the rest, and the Other family, last.
func topSeries(values map[string][]float64, limit int) []Series {
	all := []Series{}
	var other *Series
	for key, v := range values {
		s := Series{Key: key, Values: v}
		for _, x := range v {
			s.Total += x
		}
		if key == Other {
			other = &s
			continue
		}
		all = append(all, s)
	}
	slices.SortFunc(all, func(a, b Series) int {
		if a.Total != b.Total {
			if a.Total > b.Total {
				return -1
			}
			return 1
		}
		if a.Key < b.Key {
			return -1
		}
		return 1
	})
	if len(all) > limit {
		if other == nil {
			other = &Series{Key: Other, Values: make([]float64, len(all[0].Values))}
		}
		for _, s := range all[limit:] {
			for i, x := range s.Values {
				other.Values[i] += x
			}
			other.Total += s.Total
		}
		all = all[:limit]
	}
	if other != nil && other.Total > 0 {
		all = append(all, *other)
	}
	return all
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// Band is one stacked layer: per bucket, its lower and upper edge in 0..1 (0 at the
// top of the plot), drawn between evenly spaced x positions.
type Band struct {
	Index        int // position of the series in Flow.Series, which fixes its colour
	Lower, Upper []float64
	Peak         int // bucket with the thickest slice, where a label fits best
}

// Layout stacks the series around a centred baseline (silhouette). Bands are ordered by
// the bucket of their peak and alternate below and above the centre, so the earliest
// and latest favourites end up on the outside and the middle stays calm.
func Layout(series []Series) []Band {
	if len(series) == 0 || len(series[0].Values) == 0 {
		return nil
	}
	n := len(series[0].Values)
	type entry struct{ index, peak int }
	entries := []entry{}
	for i, s := range series {
		peak := 0
		for j, v := range s.Values {
			if v > s.Values[peak] {
				peak = j
			}
		}
		entries = append(entries, entry{i, peak})
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return a.peak - b.peak })
	below, above := []entry{}, []entry{}
	var sumBelow, sumAbove float64
	for _, e := range entries {
		if sumBelow <= sumAbove {
			below, sumBelow = append(below, e), sumBelow+series[e.index].Total
		} else {
			above, sumAbove = append(above, e), sumAbove+series[e.index].Total
		}
	}
	slices.Reverse(below)
	order := append(below, above...)
	totals := make([]float64, n)
	peak := 0.0
	for _, s := range series {
		for j, v := range s.Values {
			totals[j] += v
		}
	}
	for _, t := range totals {
		peak = max(peak, t)
	}
	if peak == 0 {
		return nil
	}
	// The thickest bucket fills the height; every bucket is centred on 0.5.
	stack := make([]float64, n)
	for j := range stack {
		stack[j] = 0.5 - totals[j]/peak/2
	}
	bands := []Band{}
	for _, e := range order {
		b := Band{Index: e.index, Peak: e.peak, Lower: make([]float64, n), Upper: make([]float64, n)}
		for j, v := range series[e.index].Values {
			b.Upper[j] = stack[j]
			stack[j] += v / peak
			b.Lower[j] = stack[j]
		}
		bands = append(bands, b)
	}
	return bands
}
