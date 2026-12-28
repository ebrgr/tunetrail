package sqlite

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestLastActiveAdministrator includes pending admins and independent SQLite
// connections, so serialization cannot accidentally depend on a process mutex.
func TestLastActiveAdministrator(t *testing.T) {
	for _, mode := range []string{"demote", "deactivate", "delete", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			path, err := bootstrap(t.TempDir(), true)
			require.NoError(t, err)
			a, err := sql.Open("sqlite", sqliteURI(path)+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
			require.NoError(t, err)
			defer a.Close()
			b, err := sql.Open("sqlite", sqliteURI(path)+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
			require.NoError(t, err)
			defer b.Close()
			stores := []*Sqlite{{db: a}, {db: b}}
			var journal string
			require.NoError(t, a.QueryRow(`PRAGMA journal_mode`).Scan(&journal))
			require.Equal(t, "wal", journal)
			var users []*models.User
			var sessions []*models.Session
			for _, name := range []string{"one", "two"} {
				u, err := stores[0].SaveUser(ctx, db.SaveUserOpts{Username: name, Password: "test-password", Role: models.UserRoleAdmin})
				require.NoError(t, err)
				users = append(users, u)
				session, err := admin.Login(ctx, stores[0], name, "test-password", false)
				require.NoError(t, err)
				sessions = append(sessions, session)
			}
			pending, err := stores[0].CreateListeningProfile(ctx, "Pending", "pending", "", "pending-key")
			require.NoError(t, err)
			require.NoError(t, stores[0].Exec(`UPDATE users SET role='admin' WHERE id=?`, pending.UserID))
			start := make(chan struct{})
			results := make(chan error, 2)
			var wg sync.WaitGroup
			for i := range 2 {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					op := mode
					if mode == "mixed" {
						if i == 0 {
							op = "delete"
						} else {
							op = "deactivate"
						}
					}
					if op == "delete" {
						profiles, err := stores[i].ListListeningProfiles(ctx)
						if err != nil {
							results <- err
							return
						}
						for _, p := range profiles {
							if p.UserID == users[i].ID {
								results <- stores[i].DeleteListeningProfile(ctx, p.ID, p.DisplayName, 0)
								return
							}
						}
						results <- db.ErrNotFound
						return
					}
					role, status := models.UserRoleUser, "active"
					if op == "deactivate" {
						role, status = models.UserRoleAdmin, "pending"
					}
					results <- stores[i].UpdateAccountAccess(ctx, sessions[i].ID, users[i].ID, role, status)
				}(i)
			}
			close(start)
			wg.Wait()
			success := 0
			for range 2 {
				err := <-results
				if err == nil {
					success++
				} else {
					require.ErrorIs(t, err, db.ErrLastAdmin)
				}
			}
			require.Equal(t, 1, success)
			require.Equal(t, 1, scalar(t, stores[0], `SELECT COUNT(*) FROM users WHERE role='admin' AND status='active'`))
			require.NoError(t, checkDatabase(a))
		})
	}
}

// TestAccessChangesUseCurrentSession rejects promotion by a user and stale root sessions.
func TestAccessChangesUseCurrentSession(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.db.Close()
	ctx := context.Background()
	root, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "root", Password: "test-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	user, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "user", Password: "test-password"})
	require.NoError(t, err)
	rootSession, err := admin.Login(ctx, s, "root", "test-password", false)
	require.NoError(t, err)
	userSession, err := admin.Login(ctx, s, "user", "test-password", false)
	require.NoError(t, err)
	require.ErrorIs(t, admin.ChangeAccountAccess(ctx, s, userSession.ID, user.ID, models.UserRoleAdmin, "active"), admin.ErrForbidden)
	require.ErrorIs(t, s.UpdateAccountAccess(ctx, userSession.ID, user.ID, models.UserRoleAdmin, "active"), db.ErrConflict)
	require.NoError(t, admin.ChangeAccountAccess(ctx, s, rootSession.ID, user.ID, models.UserRoleAdmin, "active"))
	// The promotion ends the user's open sessions (ISSUE-227); sign in again for the remaining assertions.
	userSession, err = admin.Login(ctx, s, "user", "test-password", false)
	require.NoError(t, err)
	require.NoError(t, admin.ChangeAccountAccess(ctx, s, rootSession.ID, root.ID, models.UserRoleUser, "active"))
	// The self-demotion also ends the root's own sessions.
	require.ErrorIs(t, admin.ChangeAccountAccess(ctx, s, rootSession.ID, root.ID, models.UserRoleAdmin, "active"), admin.ErrUnauthorized)
	require.ErrorIs(t, s.UpdateAccountAccess(ctx, rootSession.ID, root.ID, models.UserRoleAdmin, "active"), db.ErrConflict)
	require.ErrorIs(t, admin.ChangeAccountAccess(ctx, s, userSession.ID, user.ID, models.UserRoleUser, "active"), db.ErrLastAdmin)
	require.NoError(t, s.Exec(`UPDATE sessions SET expires_at=? WHERE id=?`, time.Now().Add(-time.Hour).Unix(), userSession.ID.String()))
	require.ErrorIs(t, s.UpdateAccountAccess(ctx, userSession.ID, root.ID, models.UserRoleAdmin, "active"), db.ErrConflict)
}

// TestActiveGuard verifies that only administrators able to sign in count towards the last-administrator
// guard of the database, without relying on the service's count check.
func TestActiveGuard(t *testing.T) {
	ctx := context.Background()
	s, _, _ := migrationDB(t, currentSchemaVersion)
	root, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "root", Password: "test-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	// A pending account holding the administrator role cannot sign in, so it does not protect anyone.
	testfixtures.Profile(t, s, 50, "pending", "Pending", 0)
	require.NoError(t, s.Exec(`UPDATE users SET role='admin' WHERE id=?`, 50))
	require.ErrorContains(t, s.Exec(`UPDATE users SET role='user' WHERE id=?`, root.ID), "Last administrator")
	require.ErrorContains(t, s.Exec(`UPDATE users SET status='pending',password=X'' WHERE id=?`, root.ID), "Last administrator")
	require.ErrorContains(t, s.Exec(`DELETE FROM users WHERE id=?`, root.ID), "Last administrator")
	require.NoError(t, checkDatabase(s.db))
}
