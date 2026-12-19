package milestones

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestEarnedCollection303 covers Home's presentation slots without restricting the pure catalog.
func TestEarnedCollection303(t *testing.T) {
	require.Len(t, Rules(), 35)
	require.Empty(t, Awards(nil, time.UTC).Home)
	one := Awards([]db.ProfileAward{{ID: "plays.100", EarnedAt: 100}}, time.UTC)
	require.Len(t, one.Home, 1)
	require.Zero(t, one.ExtraGroups)
	two := Awards([]db.ProfileAward{{ID: "plays.100", EarnedAt: 100}, {ID: "days.7", EarnedAt: 200}}, time.UTC)
	require.Equal(t, "days.7", two.Home[0].Level.ID)
	require.Equal(t, "plays.100", two.Home[1].Level.ID)
	require.Zero(t, two.ExtraGroups)
	rows := []db.ProfileAward{{ID: "plays.100", EarnedAt: 100}, {ID: "plays.1000", EarnedAt: 400}, {ID: "days.7", EarnedAt: 200}, {ID: "streak.7", EarnedAt: 300}, {ID: "tracks.25", EarnedAt: 500}, {ID: "artists.10", EarnedAt: 600}, {ID: "albums.10", EarnedAt: 700}, {ID: "time.60", EarnedAt: 800}, {ID: "track:1:gold", Kind: "track", Tier: "gold", EntityID: 1, PlaysAtAward: 250, EarnedAt: 900}}
	all := Awards(rows, time.FixedZone("local", -3*3600))
	require.Len(t, all.Earned, 9)
	require.Len(t, all.Home, 2)
	require.Equal(t, 5, all.ExtraGroups)
	require.Equal(t, "time.60", all.Home[0].Level.ID)
	require.Equal(t, "albums.10", all.Home[1].Level.ID)
	require.Equal(t, "track:1:gold", all.Earned[0].Level.ID)
	require.Equal(t, "1969-12-31T21:15:00-03:00", all.Earned[0].ISO)
	// Input order cannot affect ties or mutate a previous result.
	tied := []db.ProfileAward{{ID: "plays.100", EarnedAt: 100}, {ID: "days.7", EarnedAt: 100}}
	require.Equal(t, "days.7", Awards(tied, time.UTC).Home[0].Level.ID)
	require.Len(t, one.Home, 1)
}
