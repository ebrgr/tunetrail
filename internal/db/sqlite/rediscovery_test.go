package sqlite

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

var rediscoveryNow = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

// rediscoveryFixture creates two profiles and twelve recordings without listens. Scans are
// allowed to repeat at once so that each write can be observed.
func rediscoveryFixture(t *testing.T) *Sqlite {
	t.Helper()
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	s.rediscovery.interval = 0
	testfixtures.Profile(t, s, 1, "one", "One", 0)
	testfixtures.Profile(t, s, 2, "two", "Two", 0)
	execSQL(t, s, `INSERT INTO releases(id,various_artists) VALUES(1,0)`)
	for id := 1; id <= 12; id++ {
		execSQL(t, s, `INSERT INTO tracks(id,release_id,duration) VALUES(?,1,180)`, id)
		execSQL(t, s, `INSERT INTO track_aliases VALUES(?,?,'User',1)`, id, fmt.Sprintf("Track %d", id))
	}
	return s
}

// playedRepeatedly adds count listens of one occurrence, one second apart and ending at last.
func playedRepeatedly(t *testing.T, s *Sqlite, profile, track, count int, last time.Time) {
	t.Helper()
	for i := range count {
		execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(?,?,?,?)`,
			profile, track, last.Unix()-int64(i), fmt.Sprintf("%d-%d-%d-%d", profile, track, last.Unix(), i))
	}
}

// settledRediscovery returns the first finished answer of a profile. One scan runs at a time for
// the whole server, so while another one is running a first read answers Pending by design (#66).
// It waits for the scan slot before reading and repeats only a Pending answer: a finished one is
// returned as it came, so that a stale list still fails the test.
func settledRediscovery(t *testing.T, s *Sqlite, profile int32, cutoff, now time.Time) db.Rediscovery {
	t.Helper()
	ctx := db.WithProfile(context.Background(), profile)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		s.rediscovery.mu.Lock()
		running := s.rediscovery.running
		s.rediscovery.mu.Unlock()
		if running {
			continue
		}
		got, err := s.GetRediscovery(ctx, cutoff, now)
		require.NoError(t, err)
		if !got.Pending {
			return got
		}
	}
	require.FailNow(t, "rediscovery scan did not finish")
	return db.Rediscovery{}
}

func suggested(t *testing.T, s *Sqlite, profile int32) []int32 {
	t.Helper()
	got := settledRediscovery(t, s, profile, db.RediscoveryCutoff(rediscoveryNow), rediscoveryNow)
	ids := []int32{}
	for _, item := range got.Items {
		ids = append(ids, item.Track.ID)
	}
	return ids
}

// TestRediscoveryRule covers the threshold, the strict cutoff, undated events, editions of
// one recording and profile isolation.
func TestRediscoveryRule(t *testing.T) {
	s := rediscoveryFixture(t)
	cutoff := db.RediscoveryCutoff(rediscoveryNow)
	old := cutoff.AddDate(0, -1, 0)
	playedRepeatedly(t, s, 1, 1, 10, old)
	playedRepeatedly(t, s, 1, 2, 9, old)
	playedRepeatedly(t, s, 1, 3, 10, old)
	playedRepeatedly(t, s, 1, 3, 1, cutoff) // equal to the cutoff: heard "since" it
	playedRepeatedly(t, s, 1, 4, 9, old)
	playedRepeatedly(t, s, 1, 4, 1, cutoff.Add(-time.Second))
	playedRepeatedly(t, s, 1, 5, 10, time.Unix(db.DatedListenStart-1, 0))
	playedRepeatedly(t, s, 1, 6, 5, time.Unix(db.DatedListenStart-1, 0))
	playedRepeatedly(t, s, 1, 6, 5, old)
	playedRepeatedly(t, s, 1, 7, 5, old.Add(time.Hour))
	playedRepeatedly(t, s, 1, 8, 6, old.Add(2*time.Hour))
	playedRepeatedly(t, s, 2, 9, 20, old)
	playedRepeatedly(t, s, 2, 1, 1, rediscoveryNow) // another profile hearing it changes nothing for this one
	require.NoError(t, s.MergeTracks(context.Background(), 8, 7))

	require.Equal(t, []int32{7, 1, 4}, suggested(t, s, 1))
	require.Equal(t, []int32{9}, suggested(t, s, 2))

	got, err := s.GetRediscovery(db.WithProfile(context.Background(), 1), cutoff, rediscoveryNow)
	require.NoError(t, err)
	require.Equal(t, "Track 7", got.Items[0].Track.Title)
	require.Equal(t, int64(11), got.Items[0].Plays)
	require.Equal(t, old.Add(2*time.Hour).Unix(), got.Items[0].LastListen.Unix())

	// A listen dated after the clock also counts as heard since the cutoff.
	playedRepeatedly(t, s, 1, 4, 1, rediscoveryNow.Add(time.Hour))
	require.Equal(t, []int32{7, 1}, suggested(t, s, 1))
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND track_id=4 AND listened_at>?`, rediscoveryNow.Unix())

	// The other edition heard today removes the whole recording.
	playedRepeatedly(t, s, 1, 8, 1, rediscoveryNow)
	require.Equal(t, []int32{1, 4}, suggested(t, s, 1))

	// Without a profile nothing is read.
	none, err := s.GetRediscovery(context.Background(), cutoff, rediscoveryNow)
	require.NoError(t, err)
	require.Empty(t, none.Items)
	require.False(t, none.Pending)
}

// TestRediscoveryOrderAndLimit keeps five, by plays, then older last play, then recording.
func TestRediscoveryOrderAndLimit(t *testing.T) {
	s := rediscoveryFixture(t)
	old := db.RediscoveryCutoff(rediscoveryNow).AddDate(0, -1, 0)
	playedRepeatedly(t, s, 1, 1, 10, old)
	playedRepeatedly(t, s, 1, 2, 12, old)
	playedRepeatedly(t, s, 1, 3, 11, old)
	playedRepeatedly(t, s, 1, 4, 11, old.Add(-time.Hour))
	playedRepeatedly(t, s, 1, 5, 10, old)
	playedRepeatedly(t, s, 1, 6, 10, old.Add(-time.Hour))
	playedRepeatedly(t, s, 1, 7, 10, old)
	require.Equal(t, []int32{2, 4, 3, 6, 1}, suggested(t, s, 1))
}

// TestRediscoveryInvalidation holds the next scan back and checks that the cached selection
// never shows a recording just heard or deleted, and that imports appear after a new scan.
func TestRediscoveryInvalidation(t *testing.T) {
	s := rediscoveryFixture(t)
	old := db.RediscoveryCutoff(rediscoveryNow).AddDate(0, -1, 0)
	playedRepeatedly(t, s, 1, 1, 12, old)
	playedRepeatedly(t, s, 1, 2, 11, old)
	s.rediscovery.interval = time.Hour
	require.Equal(t, []int32{1, 2}, suggested(t, s, 1))

	// An import of old listens is a new candidate only after the next scan.
	playedRepeatedly(t, s, 1, 3, 20, old)
	require.Equal(t, []int32{1, 2}, suggested(t, s, 1))
	playedRepeatedly(t, s, 1, 1, 1, rediscoveryNow)
	require.Equal(t, []int32{2}, suggested(t, s, 1))
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND track_id=2 AND listened_at<?`, old.Unix()-5)
	require.Empty(t, suggested(t, s, 1))

	s.rediscovery.mu.Lock()
	s.rediscovery.entries[1].next = time.Time{}
	s.rediscovery.mu.Unlock()
	s.rediscovery.interval = 0
	s.rediscovery.firstWait = 0
	require.Eventually(t, func() bool {
		ids := suggested(t, s, 1)
		return len(ids) == 1 && ids[0] == 3
	}, 5*time.Second, 5*time.Millisecond)
}

// TestRediscoveryReconciliation merges and then splits two recordings while the next scan is held
// back: the revalidation alone must follow the current recording. Only standalone occurrences can
// be split, so this uses the ingestion path instead of the fixed tracks.
func TestRediscoveryReconciliation(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	s.rediscovery.interval = 0
	seedIdentityHistory(t, s)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, false))
	// The admitting listens are dated 1970, so they never count.
	first := standaloneOccurrence(t, s, "Song A", "", 500, "a")
	second := standaloneOccurrence(t, s, "Song B", "", 501, "b")
	old := db.RediscoveryCutoff(rediscoveryNow).AddDate(0, -1, 0)
	playedRepeatedly(t, s, 1, int(first), 12, old)
	playedRepeatedly(t, s, 1, int(second), 6, old.Add(-time.Hour))
	require.Equal(t, []int32{int32(first)}, suggested(t, s, 1))
	s.rediscovery.interval = time.Hour
	s.rediscovery.entries[1].next = time.Now().Add(time.Hour)

	plays := func() int64 {
		got, err := s.GetRediscovery(db.WithProfile(context.Background(), 1), db.RediscoveryCutoff(rediscoveryNow), rediscoveryNow)
		require.NoError(t, err)
		require.Len(t, got.Items, 1)
		return got.Items[0].Plays
	}
	merge349(t, s, second, first)
	require.Equal(t, int64(18), plays())
	split349(t, s, second)
	require.Equal(t, int64(12), plays())
}

// TestRediscoveryPendingAndShutdown checks the initial state while a scan is busy and that
// closing the store cancels and waits for a running scan.
func TestRediscoveryPendingAndShutdown(t *testing.T) {
	s := rediscoveryFixture(t)
	playedRepeatedly(t, s, 1, 1, 10, db.RediscoveryCutoff(rediscoveryNow).AddDate(0, -1, 0))
	ctx := db.WithProfile(context.Background(), 1)
	cutoff := db.RediscoveryCutoff(rediscoveryNow)

	// Another profile's scan holds the only slot: this request returns at once.
	s.rediscovery.running = true
	got, err := s.GetRediscovery(ctx, cutoff, rediscoveryNow)
	require.NoError(t, err)
	require.True(t, got.Pending)
	require.Empty(t, got.Items)
	s.rediscovery.running = false

	s.rediscovery.firstWait = 0
	_, err = s.GetRediscovery(ctx, cutoff, rediscoveryNow)
	require.NoError(t, err)
	s.rediscovery.close()
	require.False(t, s.rediscovery.running)
}

// TestRediscoveryConcurrent mixes readers of both profiles with writes under the race detector.
func TestRediscoveryConcurrent(t *testing.T) {
	s := rediscoveryFixture(t)
	old := db.RediscoveryCutoff(rediscoveryNow).AddDate(0, -1, 0)
	playedRepeatedly(t, s, 1, 1, 10, old)
	playedRepeatedly(t, s, 2, 2, 10, old)
	var wg sync.WaitGroup
	for i := range 8 {
		profile := int32(1 + i%2)
		wg.Go(func() {
			ctx := db.WithProfile(context.Background(), profile)
			for range 20 {
				got, err := s.GetRediscovery(ctx, db.RediscoveryCutoff(rediscoveryNow), rediscoveryNow)
				if err != nil {
					t.Error(err)
					return
				}
				for _, item := range got.Items {
					if item.Track.ID != profile {
						t.Errorf("profile %d received track %d", profile, item.Track.ID)
					}
				}
			}
		})
	}
	for i := range 20 {
		playedRepeatedly(t, s, 1, 3, 1, rediscoveryNow.Add(-time.Duration(i)*time.Minute))
	}
	wg.Wait()
}

// TestRediscoveryArtists368 applies the rule to artists: ten dated plays across their tracks,
// featured credits included, none since the cutoff, only for a profile active in the last 30 days.
func TestRediscoveryArtists368(t *testing.T) {
	s := rediscoveryFixture(t)
	execSQL(t, s, `INSERT INTO artists(id) VALUES(1),(2),(3)`)
	execSQL(t, s, `INSERT INTO artist_aliases VALUES(1,'Faded Artist','User',1),(2,'Present Artist','User',1),(3,'Guest Artist','User',1)`)
	// Artist 1 owns tracks 1 and 2; artist 3 is a guest on track 2; artist 2 owns track 3.
	execSQL(t, s, `INSERT INTO artist_tracks VALUES(1,1,1),(1,2,1),(3,2,0),(2,3,1)`)
	cutoff := db.RediscoveryCutoff(rediscoveryNow)
	old := cutoff.AddDate(0, -2, 0)
	playedRepeatedly(t, s, 1, 1, 6, old)
	playedRepeatedly(t, s, 1, 2, 5, old.Add(-time.Hour))
	playedRepeatedly(t, s, 1, 3, 12, old)
	playedRepeatedly(t, s, 1, 3, 1, cutoff.Add(time.Hour))
	playedRepeatedly(t, s, 2, 1, 20, old)
	ctx := db.WithProfile(context.Background(), 1)
	artists := func(ctx context.Context) []string {
		t.Helper()
		got := settledRediscovery(t, s, db.ProfileID(ctx), cutoff, rediscoveryNow)
		names := []string{}
		for _, a := range got.Artists {
			names = append(names, a.Artist.Name)
		}
		return names
	}
	// Profile 1 listened after the cutoff but not in the last 30 days: nothing vanished.
	require.Empty(t, artists(ctx))
	playedRepeatedly(t, s, 1, 4, 1, rediscoveryNow.AddDate(0, 0, -2))
	// The guest has only five plays; the present artist was heard after the cutoff.
	require.Equal(t, []string{"Faded Artist"}, artists(ctx))
	got, err := s.GetRediscovery(ctx, cutoff, rediscoveryNow)
	require.NoError(t, err)
	a := got.Artists[0]
	require.Equal(t, int64(11), a.Plays)
	require.Len(t, a.Listens, 11)
	require.Equal(t, old.Unix(), a.LastListen.Unix())
	require.True(t, a.Listens[0] < a.Listens[10])
	// Profile 2 has twenty old plays of the same artist and nothing recent.
	require.Empty(t, artists(db.WithProfile(context.Background(), 2)))
	playedRepeatedly(t, s, 2, 5, 1, rediscoveryNow.AddDate(0, 0, -1))
	require.Equal(t, []string{"Faded Artist"}, artists(db.WithProfile(context.Background(), 2)))
	// One play today brings the artist back at once, without waiting for a scan.
	playedRepeatedly(t, s, 1, 2, 1, rediscoveryNow)
	require.Empty(t, artists(ctx))
}
