package milestones

import (
	"fmt"
	"testing"

	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/stretchr/testify/require"
)

// TestAllThresholds303 independently pins every rule at n-1, n and n+1.
func TestAllThresholds303(t *testing.T) {
	cases := []struct {
		group  string
		limits []int64
		set    func(*listening.Stats, int64)
	}{
		{"plays", []int64{100, 1000, 10000, 50000, 100000}, func(s *listening.Stats, n int64) { s.ListenCount = n }},
		{"tracks", []int64{25, 100, 500, 2000, 10000}, func(s *listening.Stats, n int64) { s.TrackCount = n }},
		{"artists", []int64{10, 50, 200, 750, 2000}, func(s *listening.Stats, n int64) { s.ArtistCount = n }},
		{"albums", []int64{10, 40, 150, 500, 1500}, func(s *listening.Stats, n int64) { s.AlbumCount = n }},
		{"time", []int64{60, 600, 6000, 30000, 120000}, func(s *listening.Stats, n int64) { s.MinutesListened = n }},
		{"days", []int64{7, 30, 100, 365, 1000}, func(s *listening.Stats, n int64) { s.DaysActive = int(n) }},
		{"streak", []int64{7, 30, 60, 100, 365}, func(s *listening.Stats, n int64) { s.LongestStreak = int(n) }},
	}
	for _, tc := range cases {
		for level, n := range tc.limits {
			for _, delta := range []int64{-1, 0, 1} {
				t.Run(fmt.Sprintf("%s/%d/%+d", tc.group, n, delta), func(t *testing.T) {
					var stats listening.Stats
					tc.set(&stats, n+delta)
					got := Evaluate(stats)
					expected := level + 1
					if delta < 0 {
						expected--
					}
					require.Equal(t, expected, got.Reached)
					for _, g := range got.Groups {
						if g.ID != tc.group {
							require.Zero(t, g.Value)
							continue
						}
						require.Len(t, g.Levels, 5)
						for i, v := range g.Levels {
							require.Equal(t, fmt.Sprintf("%s.%d", tc.group, tc.limits[i]), v.ID)
							require.Equal(t, i < expected, v.Reached)
						}
					}
					if expected == 0 {
						require.Empty(t, got.Chips)
					} else {
						require.Len(t, got.Chips, 1)
						require.Equal(t, fmt.Sprintf("%s.%d", tc.group, tc.limits[expected-1]), got.Chips[0].Level.ID)
					}
				})
			}
		}
	}
}

// TestChipSelection303 proves complete family selection, import jumps, removal and fresh per-call state.
func TestChipSelection303(t *testing.T) {
	ids := func(s listening.Stats) []string {
		var result []string
		for _, c := range Evaluate(s).Chips {
			result = append(result, c.Level.ID)
		}
		return result
	}
	require.Empty(t, ids(listening.Stats{}))
	require.Equal(t, []string{"plays.10000", "days.30", "streak.7", "tracks.10000"}, ids(listening.Stats{ListenCount: 12000, DaysActive: 46, LongestStreak: 9, TrackCount: 10000}))
	require.Equal(t, []string{"days.30", "streak.7"}, ids(listening.Stats{DaysActive: 46, LongestStreak: 9}))
	require.Equal(t, []string{"streak.7", "tracks.25", "artists.10"}, ids(listening.Stats{LongestStreak: 9, TrackCount: 25, ArtistCount: 10}))
	require.Equal(t, []string{"plays.100"}, ids(listening.Stats{ListenCount: 999}))
	require.Equal(t, []string{"plays.100000"}, ids(listening.Stats{ListenCount: 10000000000}))
	original := Evaluate(listening.Stats{ListenCount: 1000})
	original.Groups[0].Levels[0].ID = "mutated"
	original.Chips[0].Level.ID = "mutated"
	require.Equal(t, "plays.100", Evaluate(listening.Stats{}).Groups[0].Levels[0].ID)
	require.Equal(t, []string{"plays.1000"}, ids(listening.Stats{ListenCount: 1000}))
}
