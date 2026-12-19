package extras

import (
	"slices"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// Phase rule (ISSUE-367). Every threshold is relative to the period, never a fixed
// number of plays, so a profile of 200 listens and one of 50 000 get comparable phases:
//   - an artist is "in focus" in a bucket when it has at least FocusShare of that
//     bucket's listens and at least FloorShare of the whole period's listens;
//   - a phase is a run of focus buckets that tolerates one quiet bucket in between;
//   - a phase lasts two buckets or more, or a single bucket with SoloShare of it.
//
// The only absolute value is that one listen is never an obsession (MinPlays).
const (
	FocusShare = 0.15
	FloorShare = 0.02
	SoloShare  = 0.30
	MinPlays   = 2
	MaxPhases  = 12 // rows drawn; the longest phases win
)

// Phase is one run of focus of an artist, as bucket indexes [From, To].
type Phase struct {
	Artist   string
	From, To int
	Plays    int64
	Share    float64 // share of the listens of the buckets it spans
}

// Length is the number of buckets the phase spans.
func (p Phase) Length() int { return p.To - p.From + 1 }

// Phases is the phase timeline of a period.
type Phases struct {
	Unit    Unit
	Buckets []Bucket
	Phases  []Phase // by start, then artist
	Total   int64
	Points  int
}

// Enough reports whether the period has buckets enough and at least one phase.
func (p Phases) Enough() bool { return p.Points >= MinPoints && len(p.Phases) > 0 }

// FindPhases applies the phase rule to the credited listens of a period.
func FindPhases(rows []db.ArtistListen, from, to time.Time, loc *time.Location) Phases {
	out := Phases{}
	if len(rows) == 0 {
		return out
	}
	// All time has no real start: the series begins at the first dated listen.
	if from.IsZero() || from.Unix() <= db.DatedListenStart {
		from = time.Unix(rows[0].ListenedAt, 0)
		for _, row := range rows {
			from = minTime(from, time.Unix(row.ListenedAt, 0))
		}
	}
	out.Unit, out.Buckets = Buckets(from, to, loc)
	n := len(out.Buckets)
	names := map[string]string{} // folded key -> first spelling seen
	plays := map[string][]int64{}
	totals := make([]int64, n)
	for _, row := range rows {
		i := Index(out.Buckets, time.Unix(row.ListenedAt, 0))
		if i < 0 {
			continue
		}
		key := strings.ToLower(row.Artist)
		if _, ok := names[key]; !ok {
			names[key], plays[key] = row.Artist, make([]int64, n)
		}
		plays[key][i] += row.Count
		totals[i] += row.Count
		out.Total += row.Count
	}
	for _, t := range totals {
		if t > 0 {
			out.Points++
		}
	}
	floor := max(int64(MinPlays), int64(FloorShare*float64(out.Total)+0.999))
	for key, values := range plays {
		focus := make([]bool, n)
		for j, v := range values {
			focus[j] = v >= floor && float64(v) >= FocusShare*float64(totals[j])
		}
		for j := 0; j < n; {
			if !focus[j] {
				j++
				continue
			}
			last := j
			for k := j + 1; k < n && k <= last+2; k++ {
				if focus[k] {
					last = k
				}
			}
			p := Phase{Artist: names[key], From: j, To: last}
			var span int64
			for k := j; k <= last; k++ {
				p.Plays += values[k]
				span += totals[k]
			}
			p.Share = float64(p.Plays) / float64(span)
			if p.Length() >= 2 || p.Share >= SoloShare {
				out.Phases = append(out.Phases, p)
			}
			j = last + 1
		}
	}
	// Keep the longest (then largest) phases, shown in chronological order.
	slices.SortFunc(out.Phases, func(a, b Phase) int {
		if a.Length() != b.Length() {
			return b.Length() - a.Length()
		}
		if a.Plays != b.Plays {
			if a.Plays > b.Plays {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Artist, b.Artist)
	})
	if len(out.Phases) > MaxPhases {
		out.Phases = out.Phases[:MaxPhases]
	}
	slices.SortFunc(out.Phases, func(a, b Phase) int {
		if a.From != b.From {
			return a.From - b.From
		}
		return strings.Compare(a.Artist, b.Artist)
	})
	return out
}

// Longest returns the longest phase (first by start on ties); ok is false when there is none.
func (p Phases) Longest() (Phase, bool) {
	if len(p.Phases) == 0 {
		return Phase{}, false
	}
	best := p.Phases[0]
	for _, ph := range p.Phases[1:] {
		if ph.Length() > best.Length() || (ph.Length() == best.Length() && ph.Plays > best.Plays) {
			best = ph
		}
	}
	return best, true
}

// Rows groups the phases by artist, in the order of each artist's first phase.
func (p Phases) Rows() [][]Phase {
	index := map[string]int{}
	rows := [][]Phase{}
	for _, ph := range p.Phases {
		i, ok := index[ph.Artist]
		if !ok {
			i = len(rows)
			index[ph.Artist] = i
			rows = append(rows, nil)
		}
		rows[i] = append(rows[i], ph)
	}
	return rows
}
