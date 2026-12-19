package milestones

import (
	"sort"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
)

// Rules exposes the pure catalog to persistence without coupling SQLite to presentation.
func Rules() []db.AchievementRule {
	var rules []db.AchievementRule
	for _, group := range Evaluate(listening.Stats{}).Groups {
		for _, level := range group.Levels {
			rules = append(rules, db.AchievementRule{ID: level.ID, Metric: group.ID, Threshold: level.Threshold})
		}
	}
	return rules
}

// Earned joins a permanent award to its immutable catalog criterion or certification entity.
type Earned struct {
	Chip
	Kind, Tier, Name string
	RouteID          int64
	At               time.Time
	ISO              string
}

// Collection has every permanent award and one highest earned representative per milestone family.
type Collection struct {
	Earned      []Earned
	Home        []Earned
	ExtraGroups int
	// ByID lets level cards show the stored earn date without a second query (milestone levels only).
	ByID map[string]Earned
}

// Awards orders stored dates deterministically; Home's two slots are a presentation choice.
// Certifications appear in the earned collection; Home continues to summarize the seven milestone families.
func Awards(rows []db.ProfileAward, zone *time.Location) Collection {
	if zone == nil {
		zone = time.UTC
	}
	catalog := map[string]Chip{}
	for _, group := range Evaluate(listening.Stats{}).Groups {
		for _, level := range group.Levels {
			catalog[level.ID] = Chip{GroupID: group.ID, Icon: group.Icon, Rule: group.Rule, Level: level}
		}
	}
	result := Collection{ByID: map[string]Earned{}}
	highest := map[string]Earned{}
	for _, row := range rows {
		at := time.Unix(row.EarnedAt, 0).In(zone)
		earned := Earned{Kind: row.Kind, Tier: row.Tier, Name: row.Name, RouteID: row.RouteID, At: at, ISO: at.Format(time.RFC3339)}
		if row.Kind == "" {
			chip, ok := catalog[row.ID]
			if !ok {
				continue
			}
			earned.Chip = chip
			result.ByID[row.ID] = earned
			prior, ok := highest[chip.GroupID]
			if !ok || prior.Level.Number < chip.Level.Number {
				highest[chip.GroupID] = earned
			}
		} else {
			earned.Chip = Chip{GroupID: "tracks", Icon: "Headphones", Level: Level{ID: row.ID, Threshold: row.PlaysAtAward}}
			if row.Kind == "album" {
				earned.GroupID = "albums"
				earned.Icon = "Disc3"
			}
		}
		result.Earned = append(result.Earned, earned)
	}
	for _, earned := range highest {
		result.Home = append(result.Home, earned)
	}
	recent := func(a, b Earned) bool {
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		return a.Level.ID < b.Level.ID
	}
	sort.Slice(result.Earned, func(i, j int) bool { return recent(result.Earned[i], result.Earned[j]) })
	sort.Slice(result.Home, func(i, j int) bool { return recent(result.Home[i], result.Home[j]) })
	if len(result.Home) > 2 {
		result.ExtraGroups = len(result.Home) - 2
		result.Home = result.Home[:2]
	}
	return result
}
