package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestRoleChangeRevokesTokensAndSessions covers the ISSUE-227 decision:
// promoting or demoting an account through the profile path revokes its pending
// activation/reset token and ends its open sessions in the same transaction, while
// the acting administrator keeps its own session and a same-role change deletes nothing.
func TestRoleChangeRevokesTokensAndSessions(t *testing.T) {
	ctx := context.Background()
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "root", Password: "root-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	rootSession, err := admin.Login(ctx, s, "root", "root-password", false)
	require.NoError(t, err)
	target, err := s.CreateListeningProfile(ctx, "Target", "target", "", "target-key")
	require.NoError(t, err)

	// The pending account has no sessions; a role change only revokes its activation token.
	activation := issue227(t, s, rootSession, target)
	require.NoError(t, admin.ChangeProfileAccountRole(ctx, s, rootSession.ID, target.ID, models.UserRoleAdmin))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM account_tokens`))
	require.ErrorIs(t, redeem227(t, s, activation), db.ErrAccountToken)

	// A change in the opposite direction revokes a freshly issued token too.
	reset := issue227(t, s, rootSession, target)
	require.NoError(t, admin.ChangeProfileAccountRole(ctx, s, rootSession.ID, target.ID, models.UserRoleUser))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM account_tokens`))
	require.ErrorIs(t, redeem227(t, s, reset), db.ErrAccountToken)

	// Activate the target and give it a live session before the session assertions.
	require.NoError(t, s.UpdateUser(ctx, db.UpdateUserOpts{ID: target.UserID, Password: "target-password"}))
	targetSession, err := admin.Login(ctx, s, "target", "target-password", false)
	require.NoError(t, err)

	// Promotion revokes the reset token and the target's sessions; the root session survives.
	token := issue227(t, s, rootSession, target)
	require.NoError(t, admin.ChangeProfileAccountRole(ctx, s, rootSession.ID, target.ID, models.UserRoleAdmin))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM account_tokens`))
	require.ErrorIs(t, redeem227(t, s, token), db.ErrAccountToken)
	require.ErrorIs(t, authenticate227(t, s, targetSession.ID), admin.ErrUnauthorized)
	require.NoError(t, authenticate227(t, s, rootSession.ID))

	// Demotion behaves the same way for a fresh session of the active target.
	targetSession, err = admin.Login(ctx, s, "target", "target-password", false)
	require.NoError(t, err)
	token = issue227(t, s, rootSession, target)
	require.NoError(t, admin.ChangeProfileAccountRole(ctx, s, rootSession.ID, target.ID, models.UserRoleUser))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM account_tokens`))
	require.ErrorIs(t, redeem227(t, s, token), db.ErrAccountToken)
	require.ErrorIs(t, authenticate227(t, s, targetSession.ID), admin.ErrUnauthorized)
	require.NoError(t, authenticate227(t, s, rootSession.ID))

	// A same-role change deletes nothing: token and sessions stay alive.
	targetSession, err = admin.Login(ctx, s, "target", "target-password", false)
	require.NoError(t, err)
	// Only the count of tokens matters here, so the new one is not kept.
	issue227(t, s, rootSession, target)
	require.NoError(t, admin.ChangeProfileAccountRole(ctx, s, rootSession.ID, target.ID, models.UserRoleUser))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM account_tokens`))
	require.NoError(t, authenticate227(t, s, targetSession.ID))
	require.NoError(t, authenticate227(t, s, rootSession.ID))
}

// TestSoleAdminKeepsAdministration proves that no path drops the only active
// administrator by accident, even though a role change now ends the account's sessions.
func TestSoleAdminKeepsAdministration(t *testing.T) {
	ctx := context.Background()
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	root, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "root", Password: "root-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	rootSession, err := admin.Login(ctx, s, "root", "root-password", false)
	require.NoError(t, err)
	var rootProfileID int32
	require.NoError(t, s.db.QueryRow(`SELECT id FROM listening_profiles WHERE user_id=?`, root.ID).Scan(&rootProfileID))
	// Self-demotion of the last active administrator is refused and rolls back cleanly.
	require.ErrorIs(t, admin.ChangeProfileAccountRole(ctx, s, rootSession.ID, rootProfileID, models.UserRoleUser), db.ErrLastAdmin)
	require.NoError(t, authenticate227(t, s, rootSession.ID))
	var role string
	require.NoError(t, s.db.QueryRow(`SELECT role FROM users WHERE id=?`, root.ID).Scan(&role))
	require.Equal(t, "admin", role)
}

func issue227(t *testing.T, s *Sqlite, session *models.Session, target *models.ListeningProfile) string {
	t.Helper()
	token, err := admin.IssueProfileAccountToken(context.Background(), s, session.ID, target.ID)
	require.NoError(t, err)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM account_tokens`))
	return token
}

func redeem227(t *testing.T, s *Sqlite, token string) error {
	t.Helper()
	return admin.RedeemProfileAccountToken(context.Background(), s, "target", token, "new-password-123")
}

func authenticate227(t *testing.T, s *Sqlite, sessionID uuid.UUID) error {
	t.Helper()
	_, err := admin.Authenticate(context.Background(), s, sessionID)
	return err
}
