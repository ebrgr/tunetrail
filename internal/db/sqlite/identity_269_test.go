package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestIdentityAtomic269 rolls both names back when the second write of either path fails.
func TestIdentityAtomic269(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.db.Close()
	ctx := context.Background()
	user, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "legacy_name", Password: "test-password", Role: "admin"})
	require.NoError(t, err)
	_, err = s.CreateListeningProfile(ctx, "Other", "other", "", "other-key")
	require.NoError(t, err)
	unchanged := func() {
		t.Helper()
		require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM users u JOIN listening_profiles p ON p.user_id=u.id WHERE u.username='legacy_name' AND p.slug='default'`))
		require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles WHERE display_name='legacy_name'`))
	}
	fresh, taken, bad := "fresh", "other", "Not Valid"
	require.ErrorIs(t, s.UpdateListeningProfile(ctx, 1, "X", &taken, nil), db.ErrIdentityTaken)
	require.ErrorIs(t, s.UpdateListeningProfile(ctx, 1, "X", &bad, nil), db.ErrInvalidInput)
	require.ErrorIs(t, s.UpdateUser(ctx, db.UpdateUserOpts{ID: user.ID, Username: taken}), db.ErrIdentityTaken)
	require.ErrorIs(t, s.UpdateUser(ctx, db.UpdateUserOpts{ID: user.ID, Username: bad}), db.ErrInvalidInput)
	unchanged()
	// Only the login is taken: the profile write succeeds first and must be undone.
	execSQL(t, s, `UPDATE users SET username='fresh' WHERE username='other'`)
	require.ErrorIs(t, s.UpdateListeningProfile(ctx, 1, "X", &fresh, nil), db.ErrIdentityTaken)
	// Only the address is taken: the login write succeeds first and must be undone.
	require.ErrorIs(t, s.UpdateUser(ctx, db.UpdateUserOpts{ID: user.ID, Username: "other"}), db.ErrIdentityTaken)
	unchanged()

	// A pending token is bound to the account and is redeemed with the new username.
	execSQL(t, s, `UPDATE users SET username='other' WHERE username='fresh'`)
	session, err := s.SaveSession(ctx, user.ID, time.Now().Add(time.Hour), false)
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, session.ID)
	require.NoError(t, s.ReplaceAccountToken(ctx, session.ID, 2, [32]byte{1}))
	renamed := "renamed"
	require.NoError(t, s.UpdateListeningProfile(ctx, 2, "Other", &renamed, nil))
	require.ErrorIs(t, s.RedeemAccountToken(ctx, "other", [32]byte{1}, "test-password"), db.ErrAccountToken)
	require.NoError(t, s.RedeemAccountToken(ctx, "renamed", [32]byte{1}, "test-password"))
}
