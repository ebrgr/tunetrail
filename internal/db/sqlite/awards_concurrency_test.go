package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/milestones"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// ISSUE-398: a commit from another connection between the history read and the award inserts must
// not fail the page. It needs a file database: the in-memory store has a single connection.
func TestAwardsSurviveConcurrentWriter398(t *testing.T) {
	cases := []struct {
		name, write string
		// Reads expected after the second visit.
		full, delta int
	}{
		{"unrelated write keeps the cache", `INSERT INTO sessions(id,user_id,created_at,expires_at) SELECT '00000000-0000-0000-0000-000000000398',id,0,0 FROM users LIMIT 1`, 1, 0},
		{"new listen is not hidden by the cache", `INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,1704067451,'concurrent')`, 2, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, err := bootstrap(t.TempDir(), true)
			require.NoError(t, err)
			s, _ := trackedFileStore(t, path)
			testfixtures.Profile(t, s, 1, "listener", "Fictional listener", awardEpoch-86400)
			seedMusic(t, s)
			awardPlays(t, s, 1, 250)
			s.awardsCache.afterRead = func() {
				s.awardsCache.afterRead = nil
				execSQL(t, s, c.write)
			}
			ctx := db.WithProfile(t.Context(), 1)
			now := time.Unix(awardEpoch+100000, 0)
			visit := func() []db.ProfileAward {
				t.Helper()
				count := int64(scalar(t, s, `SELECT COUNT(*) FROM listens WHERE profile_id=1`))
				awards, err := s.ProfileAwards(ctx, time.UTC, now, count, milestones.Rules())
				require.NoError(t, err)
				return awards
			}
			first := visit()
			require.NotEmpty(t, first)
			require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM profile_certifications WHERE tier='gold' AND kind='track'`))
			require.ElementsMatch(t, first, visit())
			require.Equal(t, c.full, s.awardsCache.fullReads)
			require.Equal(t, c.delta, s.awardsCache.deltaReads)
		})
	}
}

// ISSUE-398: a full replay whose awards are all stored already must not wait for the writer lock.
func TestAwardsReplayWithoutNewAwardsDoesNotWrite398(t *testing.T) {
	path, err := bootstrap(t.TempDir(), true)
	require.NoError(t, err)
	s, _ := trackedFileStore(t, path)
	testfixtures.Profile(t, s, 1, "listener", "Fictional listener", awardEpoch-86400)
	seedMusic(t, s)
	awardPlays(t, s, 1, 250)
	now := time.Unix(awardEpoch+100000, 0)
	first := awardList(t, s, 1, time.UTC, now)

	writer, err := s.db.Conn(t.Context())
	require.NoError(t, err)
	defer writer.Close()
	_, err = writer.ExecContext(t.Context(), `BEGIN IMMEDIATE`)
	require.NoError(t, err)
	defer func() {
		_, err := writer.ExecContext(context.Background(), `ROLLBACK`)
		require.NoError(t, err)
	}()

	s.awardsCache.entries = nil // Force a cold replay while the lock is held.
	got, err := s.ProfileAwards(db.WithProfile(t.Context(), 1), time.UTC, now, 250, milestones.Rules())
	require.NoError(t, err)
	require.ElementsMatch(t, first, got)
	require.Equal(t, 2, s.awardsCache.fullReads)
}
