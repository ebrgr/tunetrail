package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestFeedbackMigration310 upgrades existing profiles and keeps portable preferences isolated.
func TestFeedbackMigration310(t *testing.T) {
	s, _, _ := migrationDB(t, 5)
	execSQL(t, s, `INSERT INTO users(id,username,role,password) VALUES(1,'owner','admin',X'01'),(2,'other','user',X'02')`)
	execSQL(t, s, `INSERT INTO listening_profiles(id,user_id,slug,display_name,created_at) VALUES(1,1,'owner','Owner',0),(2,2,'other','Other',0)`)
	seedMusic(t, s)
	execSQL(t, s, `INSERT INTO track_aliases VALUES(1,'Preserved Song','User',1)`)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,1700000000)`)
	upgradeToCurrent(t, s)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=1`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM listening_profiles`))
	ctx := db.WithProfile(t.Context(), 1)
	other := db.WithProfile(t.Context(), 2)
	f := db.RecordingFeedback{RecordingMBID: "00000000-0000-4000-8000-000000000001", Score: 1, Created: 100}
	require.NoError(t, s.SetRecordingFeedback(ctx, f, false))
	require.NoError(t, s.SetRecordingFeedback(other, f, false))
	f.Score = -1
	f.Created = 50
	require.NoError(t, s.SetRecordingFeedback(ctx, f, true))
	values, err := s.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, values[0].Score)
	f.Created = 150
	require.NoError(t, s.SetRecordingFeedback(ctx, f, true))
	values, err = s.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Equal(t, -1, values[0].Score)
	values, err = s.RecordingFeedback(other)
	require.NoError(t, err)
	require.Equal(t, 1, values[0].Score)
	f.Score = 0
	require.NoError(t, s.SetRecordingFeedback(ctx, f, false))
	values, err = s.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Empty(t, values)
	execSQL(t, s, `DELETE FROM listening_profiles WHERE id=2`)
	values, err = s.RecordingFeedback(other)
	require.NoError(t, err)
	require.Empty(t, values)
	f.RecordingMBID = ""
	f.RecordingMSID = "00000000-0000-5000-8000-000000000002"
	f.Score = 1
	require.NoError(t, s.SetRecordingFeedback(ctx, f, false))
	require.NoError(t, s.PurgeAllData(t.Context()))
	values, err = s.RecordingFeedback(ctx)
	require.NoError(t, err)
	require.Empty(t, values)
}

// TestFeedbackMovesGeneration62 verifies that both kinds of feedback writes
// invalidate the generation shared by aggregate readers.
func TestFeedbackMovesGeneration62(t *testing.T) {
	s := mergeFixture(t)
	ctx := db.WithProfile(t.Context(), 1)
	before, err := s.dataVersion(ctx)
	require.NoError(t, err)
	for _, score := range []int{1, -1, 0} {
		require.NoError(t, s.SetRecordingFeedback(ctx, db.RecordingFeedback{
			RecordingMBID: "23456789-abcd-4321-8abc-012345678901", Score: score, Created: 1,
		}, false))
		after, err := s.dataVersion(ctx)
		require.NoError(t, err)
		require.Greater(t, after, before)
		before = after
	}
}
