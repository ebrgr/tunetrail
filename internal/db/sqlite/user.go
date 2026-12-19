package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/utils"
)

const (
	// A username holds any profile slug (ISSUE-269).
	maxUsernameLength = 64
	minUsernameLength = 1
	maxPasswordLength = 128
	minPasswordLength = 8
)

var usernameRegex = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

func validateUsername(username string) error {
	length := utf8.RuneCountInString(username)
	if length < minUsernameLength || length > maxUsernameLength {
		return errors.New("username must be between 1 and 64 characters")
	}
	if !usernameRegex.MatchString(username) {
		return errors.New("username can only contain [a-zA-Z0-9_.-]")
	}
	return nil
}

func validateAndNormalizePassword(password string) (string, error) {
	length := utf8.RuneCountInString(password)
	if length < minPasswordLength {
		return "", errors.New("password must be at least 8 characters long")
	}
	if length > maxPasswordLength {
		runes := []rune(password)
		password = string(runes[:maxPasswordLength])
	}
	return password, nil
}

// GetUserByUsername includes activation state for password authentication.
func (s *Sqlite) GetUserByUsername(ctx context.Context, username string) (*models.User, error) {
	var u models.User
	var role string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, role, password, status FROM users WHERE username = ?`,
		strings.ToLower(username)).Scan(&u.ID, &u.Username, &role, &u.Password, &u.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("GetUserByUsername: %w", err)
	}
	u.Role = models.UserRole(role)
	return &u, nil
}

// GetAdminUser retains administrative identity and its activation state.
func (s *Sqlite) GetAdminUser(ctx context.Context) (*models.User, error) {
	var u models.User
	var role string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, role, password, status FROM users WHERE role = 'admin' LIMIT 1`,
	).Scan(&u.ID, &u.Username, &role, &u.Password, &u.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("GetAdminUser: %w", err)
	}
	u.Role = models.UserRole(role)
	return &u, nil
}

// SaveUser writes an active account and its unique profile atomically.
func (s *Sqlite) SaveUser(ctx context.Context, opts db.SaveUserOpts) (*models.User, error) {
	hash, err := accountPassword(opts.Username, opts.Password)
	if err != nil {
		return nil, fmt.Errorf("SaveUser: %w", err)
	}
	if opts.Role == "" {
		opts.Role = models.UserRoleUser
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO users(username,role,password,status) VALUES(?,?,?,'active')`, strings.ToLower(opts.Username), string(opts.Role), hash)
	if err != nil {
		return nil, fmt.Errorf("SaveUser: insert: %w", err)
	}
	id64, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err = insertAccountProfile(ctx, tx, id64, strings.ToLower(opts.Username), "default"); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &models.User{
		ID:       int32(id64),
		Username: strings.ToLower(opts.Username),
		Status:   "active",
		Role:     opts.Role,
	}, nil
}

// UpdateUser activates the account and revokes sessions atomically with a password change.
// A username is also the profile address (ISSUE-269): both change in the same transaction.
func (s *Sqlite) UpdateUser(ctx context.Context, opts db.UpdateUserOpts) error {
	if opts.ID == 0 {
		return errors.New("UpdateUser: user id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("UpdateUser: BeginTx: %w", err)
	}
	defer tx.Rollback()

	if opts.Username != "" {
		if !validSlug(opts.Username) {
			return fmt.Errorf("UpdateUser: username: %w", db.ErrInvalidInput)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET username = ? WHERE id = ?`,
			opts.Username, opts.ID); err != nil {
			return fmt.Errorf("UpdateUser: username: %w", profileConstraint(err))
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE listening_profiles SET slug = ? WHERE user_id = ?`,
			opts.Username, opts.ID); err != nil {
			return fmt.Errorf("UpdateUser: slug: %w", profileConstraint(err))
		}
	}
	if opts.Password != "" {
		pw, err := validateAndNormalizePassword(opts.Password)
		if err != nil {
			return fmt.Errorf("UpdateUser: %w", err)
		}
		hash, err := utils.HashPassword([]byte(pw))
		if err != nil {
			return fmt.Errorf("UpdateUser: bcrypt: %w", err)
		}
		// Keep password storage and revocation shared with token redemption.
		if err := setAccountPassword(ctx, tx, opts.ID, hash); err != nil {
			return fmt.Errorf("UpdateUser: %w", err)
		}
	}
	return tx.Commit()
}

// setAccountPassword performs the password change and session revocation in the caller's transaction.
func setAccountPassword(ctx context.Context, tx *sql.Tx, id int32, hash []byte) error {
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password=?,status='active' WHERE id=?`, hash, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=?`, id)
	return err
}

func (s *Sqlite) SaveApiKey(ctx context.Context, opts db.SaveApiKeyOpts) (*models.ApiKey, error) {
	profileID, err := s.resolveWriteProfile(ctx, opts.ProfileID, opts.UserID)
	if err != nil {
		return nil, fmt.Errorf("SaveApiKey: %w", err)
	}
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO api_keys (key, user_id, profile_id, created_at, label) VALUES (?,?,?,?,?)`,
		opts.Key, nullableLegacyUserID(opts.UserID), profileID, now, opts.Label,
	)
	if err != nil {
		return nil, fmt.Errorf("SaveApiKey: %w", err)
	}
	id64, _ := res.LastInsertId()
	return &models.ApiKey{
		ID:        int32(id64),
		Key:       opts.Key,
		UserID:    opts.UserID,
		ProfileID: profileID,
		Label:     opts.Label,
		CreatedAt: time.Unix(now, 0).UTC(),
	}, nil
}

func (s *Sqlite) CountUsers(ctx context.Context) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count)
	return count, err
}

// ResetUserPassword preserves activation state and role while revoking sessions atomically.
func (s *Sqlite) ResetUserPassword(ctx context.Context, id int32, password string) error {
	pw, err := validateAndNormalizePassword(password)
	if err != nil {
		return fmt.Errorf("ResetUserPassword: %w", err)
	}
	hash, err := utils.HashPassword([]byte(pw))
	if err != nil {
		return fmt.Errorf("ResetUserPassword: hash: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("ResetUserPassword: begin: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE users SET password=? WHERE id=?`, hash, id)
	if err != nil {
		return fmt.Errorf("ResetUserPassword: update: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("ResetUserPassword: rows: %w", err)
	}
	if n != 1 {
		return errors.New("ResetUserPassword: user not found")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=?`, id); err != nil {
		return fmt.Errorf("ResetUserPassword: sessions: %w", err)
	}
	return tx.Commit()
}
