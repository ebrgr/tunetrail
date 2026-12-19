package extras

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

var saoPaulo, _ = time.LoadLocation("America/Sao_Paulo")

func at(y int, m time.Month, d, h int) int64 { return time.Date(y, m, d, h, 0, 0, 0, saoPaulo).Unix() }

// TestBuckets367 checks civil months of the profile timezone and the adaptive unit.
func TestBuckets367(t *testing.T) {
	from, to := time.Date(2026, 1, 1, 0, 0, 0, 0, saoPaulo), time.Date(2026, 12, 31, 23, 59, 59, 0, saoPaulo)
	unit, months := Buckets(from, to, saoPaulo)
	require.Equal(t, Month, unit)
	require.Len(t, months, 12)
	// 2026-02-01 00:30 in São Paulo is still January in UTC+0's eyes, not here.
	require.Equal(t, 1, Index(months, time.Unix(at(2026, 2, 1, 0)+1800, 0)))
	require.Equal(t, -1, Index(months, time.Unix(at(2027, 1, 1, 1), 0)))
	unit, weeks := Buckets(time.Date(2026, 3, 1, 0, 0, 0, 0, saoPaulo), time.Date(2026, 3, 31, 0, 0, 0, 0, saoPaulo), saoPaulo)
	require.Equal(t, Week, unit)
	require.Len(t, weeks, 5)
	require.Len(t, BucketsOf(Month, weeks[0].Start, weeks[4].End, saoPaulo), 2)
}

// TestGenreFlow367 checks family grouping, coverage and the minimums.
func TestGenreFlow367(t *testing.T) {
	in := &db.GenreListens{Total: 10, Rows: []db.GenreListen{
		{ListenedAt: at(2026, 1, 5, 12), Genre: "samba", Weight: 1},
		{ListenedAt: at(2026, 2, 5, 12), Genre: "mpb", Weight: 0.5},
		{ListenedAt: at(2026, 2, 5, 12), Genre: "indie rock", Weight: 0.5},
		{ListenedAt: at(2026, 3, 5, 12), Genre: "polka", Weight: 2},
	}}
	from, to := time.Date(2026, 1, 1, 0, 0, 0, 0, saoPaulo), time.Date(2026, 3, 31, 0, 0, 0, 0, saoPaulo)
	f := GenreFlow(in, from, to, saoPaulo)
	require.Equal(t, 3, f.Points)
	require.InDelta(t, 0.4, f.Coverage, 1e-9)
	require.True(t, f.Enough())
	require.Equal(t, []string{"brazilian", "rock", Other}, []string{f.Series[0].Key, f.Series[1].Key, f.Series[2].Key})
	require.Equal(t, []float64{1, 0.5, 0}, f.Series[0].Values)

	// Below 30% coverage, or with two months only, the flow is not drawn.
	in.Total = 20
	require.False(t, GenreFlow(in, from, to, saoPaulo).Enough())
	in.Total = 4
	require.False(t, GenreFlow(&db.GenreListens{Total: 4, Rows: in.Rows[:3]}, from, to, saoPaulo).Enough())

	bands := Layout(f.Series)
	require.Len(t, bands, 3)
	for j := range 3 {
		top, bottom := 1.0, 0.0
		for _, b := range bands {
			require.LessOrEqual(t, b.Upper[j], b.Lower[j])
			top, bottom = min(top, b.Upper[j]), max(bottom, b.Lower[j])
		}
		require.InDelta(t, 0.5, (top+bottom)/2, 1e-9, "centred baseline")
	}
}

// TestPhases367 checks the relative focus rule, the one quiet bucket tolerance and the
// single-bucket exception.
func TestPhases367(t *testing.T) {
	rows := []db.ArtistListen{}
	add := func(m time.Month, artist string, n int64) {
		rows = append(rows, db.ArtistListen{ListenedAt: at(2026, m, 10, 12), Artist: artist, Count: n})
	}
	for m := time.January; m <= time.December; m++ {
		add(m, "Background", 20) // a steady favourite is one long phase over the year
	}
	// A: focus in Jan, Feb, (quiet Mar), Apr -> one phase Jan..Apr.
	add(1, "A", 10)
	add(2, "A", 10)
	add(4, "A", 10)
	// B: one month only, 6 of 26 (23%) -> below the 30% solo share, no phase.
	add(6, "B", 6)
	// C: one month only, 30 of 50 (60%) -> a solo phase.
	add(9, "C", 30)
	// d: a single listen is never a phase.
	add(11, "d", 1)
	from, to := time.Date(2026, 1, 1, 0, 0, 0, 0, saoPaulo), time.Date(2026, 12, 31, 23, 0, 0, 0, saoPaulo)
	p := FindPhases(rows, from, to, saoPaulo)
	require.Equal(t, 12, p.Points)
	got := map[string][2]int{}
	for _, ph := range p.Phases {
		if ph.Artist != "Background" {
			got[ph.Artist] = [2]int{ph.From, ph.To}
		}
	}
	require.Equal(t, map[string][2]int{"A": {0, 3}, "C": {8, 8}}, got)
	longest, ok := p.Longest()
	require.True(t, ok)
	require.Equal(t, "Background", longest.Artist)
	require.True(t, p.Enough())
	require.False(t, FindPhases(nil, from, to, saoPaulo).Enough())
}
