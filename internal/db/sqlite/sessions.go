package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
)

func (s *Sqlite) SaveSession(ctx context.Context, userID int32, expiresAt time.Time, persistent bool) (*models.Session, error) {
	id := uuid.New()
	now := time.Now().Unix()
	persistentInt := 0
	if persistent {
		persistentInt = 1
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (id, user_id, created_at, expires_at, persistent) VALUES (?,?,?,?,?)`,
		id.String(), userID, now, expiresAt.Unix(), persistentInt,
	)
	if err != nil {
		return nil, fmt.Errorf("SaveSession: %w", err)
	}
	return &models.Session{
		ID:         id,
		UserID:     userID,
		CreatedAt:  time.Unix(now, 0).UTC(),
		ExpiresAt:  expiresAt,
		Persistent: persistent,
	}, nil
}

func (s *Sqlite) RefreshSession(ctx context.Context, sessionId uuid.UUID, expiresAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET expires_at = ? WHERE id = ?`,
		expiresAt.Unix(), sessionId.String())
	return err
}

func (s *Sqlite) DeleteSession(ctx context.Context, sessionId uuid.UUID) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionId.String())
	return err
}

const deleteExpiredSessionsSQL = `DELETE FROM sessions WHERE rowid IN (
	SELECT rowid FROM sessions WHERE expires_at <= ? ORDER BY expires_at, rowid LIMIT ?)`

// DeleteExpiredSessions removes one batch using the inverse of GetUserBySession's
// expiry check. Selecting and deleting in one statement preserves renewed sessions.
func (s *Sqlite) DeleteExpiredSessions(ctx context.Context, now time.Time, limit int) (int64, error) {
	if limit < 1 || limit > 500 {
		return 0, fmt.Errorf("session batch limit must be between 1 and 500")
	}
	result, err := s.db.ExecContext(ctx, deleteExpiredSessionsSQL, now.Unix(), limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired sessions: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted sessions: %w", err)
	}
	return count, nil
}

// GetUserBySession only resolves active accounts, including preserved legacy sessions.
func (s *Sqlite) GetUserBySession(ctx context.Context, sessionId uuid.UUID) (*models.User, error) {
	var u models.User
	var role string
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.role, u.password, u.status
		FROM users u JOIN sessions se ON u.id = se.user_id
		WHERE se.id = ? AND se.expires_at > ? AND u.status='active'
		LIMIT 1`,
		sessionId.String(), time.Now().Unix()).Scan(&u.ID, &u.Username, &role, &u.Password, &u.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("GetUserBySession: %w", err)
	}
	u.Role = models.UserRole(role)
	return &u, nil
}

// SaveAuthenticatedSession binds either role to the active hash, rejecting stale password authentication.
func (s *Sqlite) SaveAuthenticatedSession(ctx context.Context, userID int32, passwordHash []byte, expiresAt time.Time, persistent bool) (*models.Session, error) {
	id := uuid.New()
	now := time.Now().Unix()
	result, err := s.db.ExecContext(ctx, `INSERT INTO sessions(id,user_id,created_at,expires_at,persistent)
 SELECT ?,id,?,?,? FROM users WHERE id=? AND password=? AND status='active'`, id.String(), now, expiresAt.Unix(), persistent, userID, passwordHash)
	if err != nil {
		return nil, fmt.Errorf("SaveAuthenticatedSession: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, db.ErrConflict
	}
	return &models.Session{ID: id, UserID: userID, CreatedAt: time.Unix(now, 0).UTC(), ExpiresAt: time.Unix(expiresAt.Unix(), 0).UTC(), Persistent: persistent}, nil
}
