package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// TestAccountConstraints verifies additive NOT NULL enforcement, ownership and activation states.
func TestAccountConstraints(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.db.Close()
	ctx := context.Background()
	created, err := s.BootstrapAdministrator(ctx, db.BootstrapAdminOpts{Username: "admin", Password: "changeme", APIKey: "key"})
	require.NoError(t, err)
	require.True(t, created)
	p, err := s.CreateListeningProfile(ctx, "Pending", "pending", "", "pending-key")
	require.NoError(t, err)
	for _, q := range []string{
		`INSERT INTO listening_profiles(slug,display_name,created_at) VALUES('missing','Missing',0)`,
		`INSERT INTO listening_profiles(user_id,slug,display_name,created_at) VALUES(999,'missing','Missing',0)`,
		`INSERT INTO listening_profiles(user_id,slug,display_name,created_at) VALUES(1,'duplicate','Duplicate',0)`,
		`UPDATE listening_profiles SET user_id=NULL`, `UPDATE listening_profiles SET user_id=2 WHERE id=1`,
		`UPDATE listening_profiles SET require_login=2`, `DELETE FROM users WHERE id=2`,
		`UPDATE users SET status='active' WHERE id=2`, `UPDATE users SET password=X'' WHERE id=1`,
		`DELETE FROM users WHERE id=1`, `UPDATE users SET role='user' WHERE id=1`,
	} {
		_, err = s.db.Exec(q)
		require.Error(t, err, q)
	}
	require.Zero(t, scalar(t, s, `SELECT SUM(require_login) FROM listening_profiles`))
	pending, err := s.GetUserByUsername(ctx, "pending")
	require.NoError(t, err)
	require.Equal(t, "pending", pending.Status)
	_, err = admin.Login(ctx, s, "pending", "anything", false)
	require.ErrorIs(t, err, admin.ErrUnauthorized)
	// Even an invalidly promoted pending account cannot authenticate using an empty hash.
	execSQL(t, s, `UPDATE users SET role='admin' WHERE id=?`, pending.ID)
	_, err = s.SaveAuthenticatedSession(ctx, pending.ID, []byte{}, time.Now().Add(time.Hour), false)
	require.ErrorIs(t, err, db.ErrConflict)
	require.NoError(t, s.UpdateUser(ctx, db.UpdateUserOpts{ID: pending.ID, Password: "activated-password"}))
	active, err := s.GetUserByUsername(ctx, "pending")
	require.NoError(t, err)
	require.Equal(t, "active", active.Status)
	require.NoError(t, bcrypt.CompareHashAndPassword(active.Password, []byte("activated-password")))
	require.NoError(t, s.DeleteListeningProfile(ctx, p.ID, "Pending", 0))
	require.NoError(t, checkDatabase(s.db))
}

// TestProfileCreationCollisionAndRollback refuses a taken identifier and rolls back a failed key creation.
func TestProfileCreationCollisionAndRollback(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.db.Close()
	ctx := context.Background()
	_, err = s.CreateListeningProfile(ctx, "First", "first", "", "1")
	require.NoError(t, err)
	_, err = s.CreateListeningProfile(ctx, "Again", "first", "", "2")
	require.ErrorIs(t, err, db.ErrConflict)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM users`))
	_, err = s.CreateListeningProfile(ctx, "Bad key", "bad-key", "", "1")
	require.Error(t, err)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM users`))
	require.NoError(t, checkDatabase(s.db))
}

// TestBootstrapOriginalV2Defaults preserves configured bootstrap after migration, without extra users.
func TestBootstrapOriginalV2Defaults(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			s, _, source := migrationDB(t, 2)
			if existing {
				execSQL(t, s, `INSERT INTO users(id,username,role,password) VALUES(9,'existing','admin',X'01')`)
			}
			require.NoError(t, cfg.Load(func(string) string { return "" }, "test"))
			require.Equal(t, "default", cfg.DefaultUsername())
			require.Equal(t, "changeme", cfg.DefaultPassword())
			path, err := bootstrap(filepath.Dir(source), true)
			require.NoError(t, err)
			conn, err := openExisting(path)
			require.NoError(t, err)
			defer conn.Close()
			upgraded := &Sqlite{db: conn}
			created, err := upgraded.BootstrapAdministrator(context.Background(), db.BootstrapAdminOpts{Username: cfg.DefaultUsername(), Password: cfg.DefaultPassword(), APIKey: "default-key"})
			require.NoError(t, err)
			require.Equal(t, !existing, created)
			require.Equal(t, 1, scalar(t, upgraded, `SELECT COUNT(*) FROM users`))
			require.NoError(t, checkDatabase(conn))
			if !existing {
				// ISSUE-275: the first account is "default", the same as its profile address.
				u, err := upgraded.GetUserByUsername(context.Background(), "default")
				require.NoError(t, err)
				require.Equal(t, models.UserRoleAdmin, u.Role)
				require.Equal(t, "active", u.Status)
				require.NoError(t, bcrypt.CompareHashAndPassword(u.Password, []byte("changeme")))
				require.Equal(t, 1, scalar(t, upgraded, `SELECT COUNT(*) FROM api_keys k JOIN listening_profiles p ON p.id=k.profile_id WHERE p.user_id=1 AND k.label='Default'`))
				require.Equal(t, 1, scalar(t, upgraded, `SELECT COUNT(*) FROM listening_profiles WHERE user_id=1 AND slug='default'`))
			} else {
				// An existing database keeps its only account and creates no "default" user (ISSUE-275).
				require.Equal(t, 1, scalar(t, upgraded, `SELECT COUNT(*) FROM users WHERE username='existing'`))
			}
		})
	}
}

// TestBootstrapUsernameOverride275 gives the first profile the overridden username as its address.
func TestBootstrapUsernameOverride275(t *testing.T) {
	path, err := bootstrap(t.TempDir(), true)
	require.NoError(t, err)
	conn, err := openExisting(path)
	require.NoError(t, err)
	defer conn.Close()
	s := &Sqlite{db: conn}
	created, err := s.BootstrapAdministrator(context.Background(), db.BootstrapAdminOpts{Username: "maria", Password: "secret-pass", APIKey: "k"})
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles p JOIN users u ON u.id=p.user_id WHERE u.username='maria' AND p.slug='maria'`))
}

// TestConcurrentAccountMutations serializes bootstrap and deletion through SQLite write locks.
func TestConcurrentAccountMutations(t *testing.T) {
	path, err := bootstrap(t.TempDir(), true)
	require.NoError(t, err)
	a, err := sql.Open("sqlite", sqliteURI(path)+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	defer a.Close()
	s := &Sqlite{db: a}
	ctx := context.Background()
	opts := db.BootstrapAdminOpts{Username: "admin", Password: "changeme", APIKey: "key"}
	results := make(chan bool, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created, e := s.BootstrapAdministrator(ctx, opts)
			results <- created
			errs <- e
		}()
	}
	wg.Wait()
	count := 0
	for range 2 {
		require.NoError(t, <-errs)
		if <-results {
			count++
		}
	}
	require.Equal(t, 1, count)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "second-admin", Password: "changeme", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	for _, id := range []int32{1, 2} {
		wg.Add(1)
		go func(id int32) {
			defer wg.Done()
			name := "admin"
			if id == 2 {
				name = "second-admin"
			}
			errs <- s.DeleteListeningProfile(ctx, id, name, 0)
		}(id)
	}
	wg.Wait()
	one, two := <-errs, <-errs
	// Exactly one deletion succeeds; the other is refused for being the last administrator.
	require.True(t, (one == nil && errors.Is(two, db.ErrLastAdmin)) || (two == nil && errors.Is(one, db.ErrLastAdmin)), fmt.Sprint(one, two))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM users WHERE role='admin'`))
	require.NoError(t, checkDatabase(a))
}

// TestAccountPairWriteRollback rejects partial bootstrap and failed account/profile writes.
func TestAccountPairWriteRollback(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.db.Close()
	ctx := context.Background()
	execSQL(t, s, `CREATE TRIGGER fail_initial_key BEFORE INSERT ON api_keys BEGIN SELECT RAISE(ABORT,'injected key failure'); END`)
	created, err := s.BootstrapAdministrator(ctx, db.BootstrapAdminOpts{Username: "admin", Password: "changeme", APIKey: "key"})
	require.Error(t, err)
	require.False(t, created)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM users`))
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles`))
	execSQL(t, s, `DROP TRIGGER fail_initial_key; CREATE TRIGGER fail_profile BEFORE INSERT ON listening_profiles BEGIN SELECT RAISE(ABORT,'injected profile failure'); END`)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "test", Password: "changeme"})
	require.Error(t, err)
	require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM users`))
}

// TestConcurrentAdminDemotions ensures the database guard protects the last role across writers.
func TestConcurrentAdminDemotions(t *testing.T) {
	path, err := bootstrap(t.TempDir(), true)
	require.NoError(t, err)
	conn, err := sql.Open("sqlite", sqliteURI(path)+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	defer conn.Close()
	s := &Sqlite{db: conn}
	for _, name := range []string{"one", "two"} {
		_, err = s.SaveUser(context.Background(), db.SaveUserOpts{Username: name, Password: "changeme", Role: models.UserRoleAdmin})
		require.NoError(t, err)
	}
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []int{1, 2} {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, e := conn.Exec(`UPDATE users SET role='user' WHERE id=?`, id)
			errs <- e
		}(id)
	}
	wg.Wait()
	one, two := <-errs, <-errs
	require.True(t, (one == nil) != (two == nil))
	require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM users WHERE role='admin'`))
	require.NoError(t, checkDatabase(conn))
}

// TestAccountsIncompleteLayout refuses missing guards and broken bidirectional cardinality.
func TestAccountsIncompleteLayout(t *testing.T) {
	for _, damage := range []string{
		`INSERT INTO users(username,password) VALUES('orphan',X'01')`,
		`DROP TRIGGER trg_profile_owner_required`,
		`DROP INDEX idx_listening_profiles_user_id`,
		`DROP TRIGGER trg_profile_owner_immutable; UPDATE listening_profiles SET user_id=NULL`,
	} {
		t.Run(damage, func(t *testing.T) {
			s, err := NewInMemory()
			require.NoError(t, err)
			defer s.db.Close()
			_, err = s.BootstrapAdministrator(context.Background(), db.BootstrapAdminOpts{Username: "admin", Password: "changeme", APIKey: "key"})
			require.NoError(t, err)
			execSQL(t, s, damage)
			require.Error(t, checkDatabase(s.db))
		})
	}
}

// TestAccountProfileSlugCollisions preserves existing profiles and rolls back exhausted allocations.
func TestAccountProfileSlugCollisions(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		t.Run(fmt.Sprint(exhausted), func(t *testing.T) {
			s, err := NewInMemory()
			require.NoError(t, err)
			defer s.db.Close()
			ctx := context.Background()
			// Leave account ID 10 available while occupying the slugs it would normally receive.
			execSQL(t, s, `INSERT INTO users(id,username,password) VALUES(1,'owner',X'01'); INSERT INTO listening_profiles(user_id,slug,display_name,created_at) VALUES(1,'user-10','Owner',0)`)
			if exhausted {
				for n := 2; n <= 9; n++ {
					execSQL(t, s, `INSERT INTO users(id,username,password) VALUES(?,?,X'01')`, n, fmt.Sprintf("owner-%d", n))
					execSQL(t, s, `INSERT INTO listening_profiles(user_id,slug,display_name,created_at) VALUES(?,?,?,0)`, n, fmt.Sprintf("user-10-%d", n), fmt.Sprintf("Owner %d", n))
				}
			} else {
				execSQL(t, s, `INSERT INTO users(id,username,password) VALUES(9,'other-owner',X'01'); INSERT INTO listening_profiles(user_id,slug,display_name,created_at) VALUES(9,'other-owner','Other',0)`)
			}
			user, err := s.SaveUser(ctx, db.SaveUserOpts{Username: "new-account", Password: "changeme"})
			if exhausted {
				require.ErrorIs(t, err, db.ErrConflict)
				require.Nil(t, user)
				require.Equal(t, 9, scalar(t, s, `SELECT COUNT(*) FROM users`))
			} else {
				require.NoError(t, err)
				require.EqualValues(t, 10, user.ID)
				p, err := s.GetListeningProfile(ctx, "user-10-2")
				require.NoError(t, err)
				require.Equal(t, "new-account", p.DisplayName)
			}
			require.Equal(t, 1, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles WHERE slug='user-10' AND display_name='Owner'`))
			require.NoError(t, checkDatabase(s.db))
		})
	}
}

// TestPendingUsernameBoundaries gives a new pair one identifier and refuses a taken username (ISSUE-269).
func TestPendingUsernameBoundaries(t *testing.T) {
	for _, slug := range []string{strings.Repeat("a", 64), strings.Repeat("a", 31) + "-" + strings.Repeat("b", 32), "a-" + strings.Repeat("b", 62)} {
		t.Run(slug, func(t *testing.T) {
			s, err := NewInMemory()
			require.NoError(t, err)
			defer s.db.Close()
			ctx := context.Background()
			for _, current := range []string{slug, slug[:63] + "c"} {
				p, err := s.CreateListeningProfile(ctx, current, current, "", current)
				require.NoError(t, err)
				var login string
				require.NoError(t, s.db.QueryRow(`SELECT u.username FROM users u JOIN listening_profiles p ON p.user_id=u.id WHERE p.id=?`, p.ID).Scan(&login))
				require.Equal(t, current, login)
			}
			execSQL(t, s, `INSERT INTO users(username,password) VALUES('taken',X'01')`)
			_, err = s.CreateListeningProfile(ctx, "Taken", "taken", "", "taken-key")
			require.ErrorIs(t, err, db.ErrIdentityTaken)
			require.Zero(t, scalar(t, s, `SELECT COUNT(*) FROM listening_profiles WHERE slug='taken'`))
		})
	}
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.db.Close()
	tx, err := s.db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = insertPendingAccount(context.Background(), tx, "INVALID/LOGIN")
	require.ErrorIs(t, err, db.ErrInvalidInput)
}
