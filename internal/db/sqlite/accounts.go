package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// accountPassword preserves the existing validators, normalization and hashing cost.
func accountPassword(username, password string) ([]byte, error) {
	if err := validateUsername(username); err != nil {
		return nil, err
	}
	pw, err := validateAndNormalizePassword(password)
	if err != nil {
		return nil, err
	}
	return utils.HashPassword([]byte(pw))
}

// identifierCandidate keeps deterministic suffixes inside an ASCII identifier's size limit.
func identifierCandidate(base string, maxLength, attempt int) string {
	suffix := ""
	if attempt > 1 {
		suffix = fmt.Sprintf("-%d", attempt)
	}
	if len(base) > maxLength-len(suffix) {
		base = base[:maxLength-len(suffix)]
	}
	return base + suffix
}

// insertAccountProfile replaces the retired trigger and avoids occupied public slugs. first is the
// address of the first profile: "default", or the bootstrap username so username = address (ISSUE-275).
func insertAccountProfile(ctx context.Context, tx *sql.Tx, id int64, username, first string) error {
	var occupied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM listening_profiles)`).Scan(&occupied); err != nil {
		return err
	}
	base := fmt.Sprintf("user-%d", id)
	if !occupied {
		base = first
	}
	for attempt := 1; attempt <= 9; attempt++ {
		slug := identifierCandidate(base, 64, attempt)
		result, err := tx.ExecContext(ctx, `INSERT INTO listening_profiles(user_id,slug,display_name,created_at)
		SELECT ?,?,?,unixepoch() WHERE NOT EXISTS(SELECT 1 FROM listening_profiles WHERE slug=?)`, id, slug, username, slug)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
	}
	return db.ErrConflict
}

// schemaReservedSlugs mirrors the listening_profiles slug CHECK of the frozen schema (ISSUE-275).
var schemaReservedSlugs = map[string]bool{"admin": true, "apis": true, "image": true, "public": true, "artist": true,
	"album": true, "track": true, "chart": true, "listens": true, "rewind": true, "theme-helper": true}

// insertPendingAccount creates the login of a new profile: the username is its slug (ISSUE-269).
// A taken username refuses the pair instead of receiving a different name.
func insertPendingAccount(ctx context.Context, tx *sql.Tx, slug string) (int64, error) {
	if !validSlug(slug) {
		return 0, fmt.Errorf("pending account username: %w", db.ErrInvalidInput)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO users(username,role,password,status) VALUES(?,'user',X'','pending')`, slug)
	if err != nil {
		return 0, profileConstraint(err)
	}
	return result.LastInsertId()
}

// BootstrapAdministrator creates the first account, profile and key as one write transaction.
// Existing accounts, even without an administrator, never trigger automatic elevation.
func (s *Sqlite) BootstrapAdministrator(ctx context.Context, opts db.BootstrapAdminOpts) (bool, error) {
	hash, err := accountPassword(opts.Username, opts.Password)
	if err != nil {
		return false, fmt.Errorf("bootstrap password: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	username := strings.ToLower(opts.Username)
	result, err := tx.ExecContext(ctx, `INSERT INTO users(username,role,password,status) SELECT ?,'admin',?,'active' WHERE NOT EXISTS(SELECT 1 FROM users)`, username, hash)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	id, err := result.LastInsertId()
	if err != nil {
		return false, err
	}
	// The engine refuses a username that is not a valid address before this point (ISSUE-275);
	// callers that bypass it, such as tests, keep the historical "default" address.
	first := "default"
	if validSlug(username) && !schemaReservedSlugs[username] {
		first = username
	}
	if err = insertAccountProfile(ctx, tx, id, username, first); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO api_keys(key,user_id,profile_id,label,created_at) SELECT ?,?,id,'Default',unixepoch() FROM listening_profiles WHERE user_id=?`, opts.APIKey, id, id)
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
