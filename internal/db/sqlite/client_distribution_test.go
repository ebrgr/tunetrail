package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// clientFixture prepares two profiles, a small catalog and one empty-client profile state.
func clientFixture(t *testing.T) *Sqlite {
	t.Helper()
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	testfixtures.Profile(t, s, 1, "alpha", "Alpha", 1)
	testfixtures.Profile(t, s, 2, "beta", "Beta", 1)
	require.NoError(t, s.Exec(`INSERT INTO artists(id) VALUES(1);
	INSERT INTO artist_aliases VALUES(1,'Fictional Artist','User',1);
	INSERT INTO releases(id,various_artists) VALUES(1,0);
	INSERT INTO release_aliases VALUES(1,'Fictional Album','User',1);
	INSERT INTO artist_releases VALUES(1,1,1);
	INSERT INTO tracks(id,release_id,duration) VALUES(1,1,180),(2,1,240);
	INSERT INTO track_aliases VALUES(1,'One','User',1),(2,'Two','User',1);
	INSERT INTO artist_tracks VALUES(1,1,1),(1,2,1)`))
	return s
}

// TestClientDistributionGroupsFinalListens checks raw client groups, ordering, profile
// isolation and the dated cutoff that keeps all-time sums coherent with the temporal charts.
func TestClientDistributionGroupsFinalListens(t *testing.T) {
	s := clientFixture(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, listen := range []db.SaveListenOpts{
		{ProfileID: 1, TrackID: 1, Time: now, Client: "spotify"},
		{ProfileID: 1, TrackID: 1, Time: now.Add(time.Minute), Client: " spotify "},
		{ProfileID: 1, TrackID: 2, Time: now.Add(2 * time.Minute), Client: ""},
		{ProfileID: 1, TrackID: 2, Time: now.Add(3 * time.Minute), Client: ""},
		{ProfileID: 1, TrackID: 1, Time: now.Add(4 * time.Minute), Client: "unknown_app"},
		{ProfileID: 2, TrackID: 1, Time: now, Client: "navidrome"},
	} {
		testfixtures.OccurrenceListen(t, s, listen)
	}
	// An undated event must stay out of every slice, including all-time.
	require.NoError(t, s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,client,event_id,origin)
		VALUES(1,1,0,'spotify','undated-fixture','legacy')`))
	tf := db.Timeframe{Period: db.PeriodAllTime, To: now.Add(time.Hour), Resolved: true}
	rows, err := s.ClientDistribution(db.WithProfile(t.Context(), 1), tf)
	require.NoError(t, err)
	// The store groups without ordering; presentation sorts. Compare as a set.
	require.ElementsMatch(t, []db.ClientCount{
		{Client: "", Count: 2},
		{Client: " spotify ", Count: 1},
		{Client: "spotify", Count: 1},
		{Client: "unknown_app", Count: 1},
	}, rows)
	var sum int64
	for _, row := range rows {
		sum += row.Count
	}
	require.EqualValues(t, 5, sum)
	// Another profile sees only its own declared clients.
	other, err := s.ClientDistribution(db.WithProfile(t.Context(), 2), tf)
	require.NoError(t, err)
	require.Equal(t, []db.ClientCount{{Client: "navidrome", Count: 1}}, other)
	// A rolling range keeps the same dated events and drops the events outside it.
	window := db.Timeframe{From: now.Add(-90 * time.Second), To: now.Add(90 * time.Second), Resolved: true}
	windowed, err := s.ClientDistribution(db.WithProfile(t.Context(), 1), window)
	require.NoError(t, err)
	require.ElementsMatch(t, []db.ClientCount{{Client: " spotify ", Count: 1}, {Client: "spotify", Count: 1}}, windowed)
}

// TestClientDistributionEmptyProfile returns no groups without inventing a category.
func TestClientDistributionEmptyProfile(t *testing.T) {
	s := clientFixture(t)
	tf := db.Timeframe{Period: db.PeriodAllTime, To: time.Now(), Resolved: true}
	rows, err := s.ClientDistribution(db.WithProfile(t.Context(), 1), tf)
	require.NoError(t, err)
	require.Empty(t, rows)
}
