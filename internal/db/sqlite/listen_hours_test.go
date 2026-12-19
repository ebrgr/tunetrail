package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestFingerprintHoursProfileAndDST262 checks repeated civil hours and the shared fingerprint clock.
func TestFingerprintHoursProfileAndDST262(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `DELETE FROM listens`)
	first := time.Date(2024, 11, 3, 5, 30, 0, 0, time.UTC).Unix()
	second := time.Date(2024, 11, 3, 6, 30, 0, 0, time.UTC).Unix()
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,?),(1,1,?),(2,2,?)`, first, second, second)
	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	tf := db.Timeframe{From: time.Unix(first, 0), To: time.Unix(second, 0), Timezone: loc, Resolved: true}
	fingerprint, err := s.GetListeningFingerprint(db.WithProfile(t.Context(), 1), tf, false)
	require.NoError(t, err)
	require.EqualValues(t, 2, fingerprint.Hours[1])
	require.Len(t, fingerprint.ActiveDates, 1)
	beta, err := s.GetListeningFingerprint(db.WithProfile(t.Context(), 2), tf, false)
	require.NoError(t, err)
	require.EqualValues(t, 1, beta.Hours[1])
	tf.Timezone = time.UTC
	fingerprint, err = s.GetListeningFingerprint(db.WithProfile(t.Context(), 1), tf, false)
	require.NoError(t, err)
	require.EqualValues(t, 1, fingerprint.Hours[5])
	require.EqualValues(t, 1, fingerprint.Hours[6])
	tf.To = time.Unix(first, 0)
	fingerprint, err = s.GetListeningFingerprint(db.WithProfile(t.Context(), 1), tf, false)
	require.NoError(t, err)
	require.EqualValues(t, 1, fingerprint.Hours[5])
	require.Zero(t, fingerprint.Hours[6])
	_, err = s.GetListeningFingerprint(t.Context(), tf, false)
	require.Error(t, err)
}
