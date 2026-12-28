// Package milestones defines immutable history criteria and presents permanent earned awards.
package milestones

import (
	"slices"
	"strconv"

	"github.com/ebrgr/tunetrail/internal/listening"
)

// Level has a stable rule ID shared with future achievement implementations.
type Level struct {
	ID, Name  string
	Number    int
	Threshold int64
	Reached   bool
}

// Group keeps the source value and every criterion together, independently of locale.
type Group struct {
	ID, Name, Icon, Rule string
	Value                int64
	Levels               []Level
}

// Chip describes one milestone criterion independently of its earned date.
type Chip struct {
	GroupID, Icon, Rule string
	Level               Level
}

// Snapshot is a pure projection of the same historical totals shown on the Home.
type Snapshot struct {
	Groups  []Group
	Chips   []Chip
	Reached int
}

// Evaluate returns fresh catalog values; callers cannot mutate another profile's result.
// IDs and thresholds are immutable contracts: a changed rule needs a new ID.
func Evaluate(stats listening.Stats) Snapshot {
	definitions := []struct {
		id, name, icon, rule string
		names                [5]string
		value                int64
		thresholds           [5]int64
	}{
		{
			id:         "plays",
			name:       "Plays",
			icon:       "Music2",
			rule:       "{{.N}} plays",
			names:      [5]string{"Starting the trail", "Finding a rhythm", "A path in music", "A long journey", "An open horizon"},
			value:      stats.ListenCount,
			thresholds: [5]int64{100, 1000, 10000, 50000, 100000},
		},
		{
			id:         "tracks",
			name:       "Distinct tracks",
			icon:       "Headphones",
			rule:       "{{.N}} distinct tracks",
			names:      [5]string{"First choices", "A map of songs", "A growing collection", "A sound archive", "A universe of tracks"},
			value:      stats.TrackCount,
			thresholds: [5]int64{25, 100, 500, 2000, 10000},
		},
		{
			id:         "artists",
			name:       "Artists",
			icon:       "UsersRound",
			rule:       "{{.N}} distinct artists",
			names:      [5]string{"New voices", "Sounds meet", "A wider stage", "Musical routes", "A world of artists"},
			value:      stats.ArtistCount,
			thresholds: [5]int64{10, 50, 200, 750, 2000},
		},
		{
			id:         "albums",
			name:       "Albums",
			icon:       "Disc3",
			rule:       "{{.N}} distinct albums",
			names:      [5]string{"The first shelf", "A living shelf", "A room of records", "An album archive", "A library of covers"},
			value:      stats.AlbumCount,
			thresholds: [5]int64{10, 40, 150, 500, 1500},
		},
		{
			id:         "time",
			name:       "Registered time",
			icon:       "History",
			rule:       "{{.N}} registered minutes",
			names:      [5]string{"An hour in music", "Ten hours of soundtrack", "A hundred hours added", "Five hundred hours", "Two thousand hours"},
			value:      stats.MinutesListened,
			thresholds: [5]int64{60, 600, 6000, 30000, 120000},
		},
		{
			id:         "days",
			name:       "Days with music",
			icon:       "ListChecks",
			rule:       "{{.N}} days with music",
			names:      [5]string{"Seven musical dates", "Thirty days of soundtrack", "A hundred days in notes", "365 days with music", "A thousand days of history"},
			value:      int64(stats.DaysActive),
			thresholds: [5]int64{7, 30, 100, 365, 1000},
		},
		{
			id:         "streak",
			name:       "Longest streak",
			icon:       "HeartPulse",
			rule:       "{{.N}} consecutive days",
			names:      [5]string{"A week in a row", "Thirty in a row", "Sixty without a gap", "A hundred days in a row", "365 days in a row"},
			value:      int64(stats.LongestStreak),
			thresholds: [5]int64{7, 30, 60, 100, 365},
		},
	}
	result := Snapshot{Groups: make([]Group, 0, len(definitions))}
	for _, d := range definitions {
		g := Group{ID: d.id, Name: d.name, Icon: d.icon, Rule: d.rule, Value: d.value, Levels: make([]Level, 0, len(d.thresholds))}
		for i, threshold := range d.thresholds {
			level := Level{ID: d.id + "." + strconv.FormatInt(threshold, 10), Name: d.names[i], Number: i + 1, Threshold: threshold, Reached: d.value >= threshold}
			g.Levels = append(g.Levels, level)
			if level.Reached {
				result.Reached++
			}
		}
		result.Groups = append(result.Groups, g)
	}
	// Return one highest current level for every family; presentation chooses its own slots.
	for _, id := range []string{"plays", "days", "streak", "tracks", "artists", "albums", "time"} {
		for _, g := range result.Groups {
			if g.ID != id {
				continue
			}
			for _, level := range slices.Backward(g.Levels) {
				if level.Reached {
					result.Chips = append(result.Chips, Chip{GroupID: g.ID, Icon: g.Icon, Rule: g.Rule, Level: level})
					break
				}
			}
		}
	}
	return result
}
