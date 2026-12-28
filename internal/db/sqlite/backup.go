package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// backupBeforeProfiles takes a consistent SQLite snapshot, including committed WAL
// pages. Unlike copying koito.db, VACUUM INTO also works with an active WAL.
// A backup failure prevents migration. Fresh or already-migrated DBs are skipped.
// A database without a version 3 row is not migrated yet, so ErrNoRows is not a failure.
func backupBeforeProfiles(ctx context.Context, conn *sql.DB, databasePath string) (string, error) {
	var existing bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'users')`).Scan(&existing); err != nil {
		return "", err
	}
	if !existing {
		return "", nil
	}
	var applied bool
	err := conn.QueryRowContext(ctx, `SELECT is_applied FROM goose_db_version WHERE version_id = 3 ORDER BY id DESC LIMIT 1`).Scan(&applied)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if applied {
		return "", nil
	}
	f, err := os.CreateTemp(filepath.Dir(databasePath), filepath.Base(databasePath)+".pre-profiles-*.bak")
	if err != nil {
		return "", err
	}
	filename := f.Name()
	if err := f.Close(); err != nil {
		os.Remove(filename) //nolint:errcheck // best-effort cleanup of the partial file; the first error is returned
		return "", err
	}
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, filename); err != nil {
		os.Remove(filename) //nolint:errcheck // best-effort cleanup of the partial file; the first error is returned
		return "", fmt.Errorf("snapshot: %w", err)
	}
	return filename, nil
}

// backupBeforeUpgrade snapshots each supported source with its committed WAL: a Koito database before the
// consolidated migration, or the consolidated schema before a later one.
func backupBeforeUpgrade(ctx context.Context, conn *sql.DB, databasePath string, version int) (string, error) {
	if version < 3 {
		return backupBeforeProfiles(ctx, conn, databasePath)
	}
	filename, err := tempDatabase(filepath.Dir(databasePath), filepath.Base(databasePath)+".pre-upgrade-*.bak")
	if err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, filename); err != nil {
		os.Remove(filename) //nolint:errcheck // best-effort cleanup of the partial file; the first error is returned
		return "", fmt.Errorf("pre-upgrade snapshot: %w", err)
	}
	return filename, nil
}
