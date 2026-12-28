package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	migrations "github.com/ebrgr/tunetrail/db/migrations_sqlite"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/pressly/goose/v3"
	"github.com/rs/zerolog"
	sqlitedriver "modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

// currentSchemaVersion is the latest embedded migration understood by bootstrap. Version 3 is the
// consolidated schema, which Koito v2 reaches in one step (ISSUE-195); later migrations follow it. Version 4
// makes the metadata rules server-wide (ISSUE-270); version 5 lets them use regular expressions (ISSUE-137);
// version 6 adds recording feedback (ISSUE-310) and version 7 the hidden Home sections (ISSUE-359). Version 8 stores permanent profile awards (ISSUE-303).
const currentSchemaVersion = 8

// consolidatedApplicationID is the PRAGMA application_id written by the consolidated migration. The
// development versions used the numbers 3 to 33 with other schemas and the same goose history, so the
// mark, not the number, tells their databases apart. Every later migration keeps it.
const consolidatedApplicationID = 0x54545331

// errDevelopmentSchema refuses a database of a development version, which has no upgrade path.
var errDevelopmentSchema = errors.New("this database comes from a TuneTrail development version (schema 3 to 33), " +
	"which cannot be upgraded; it was left unchanged. To keep its history, export every profile as JSON with " +
	"the TuneTrail version that last opened it, move all database files out of the data directory and import " +
	"the exports into the new database. A Koito database at schema 2 upgrades directly")

// migrationFiles is the source of the migrations that change databases. Recovery tests replace it to make a
// statement fail in the middle of an upgrade.
var migrationFiles fs.FS = migrations.Files

// regularFile rejects links and special files before opening database components.
func regularFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("unsafe database path %s", path)
	}
	return true, nil
}

// legacyDigest detects changes to the original database and its committed WAL.
func legacyDigest(path string) (string, error) {
	h := sha256.New()
	for _, name := range []string{path, path + "-wal"} {
		present, err := regularFile(name)
		if err != nil {
			return "", err
		}
		// SQLite may create an empty WAL while opening a clean database.
		if present && name == path+"-wal" {
			info, err := os.Stat(name)
			if err != nil {
				return "", err
			}
			if info.Size() == 0 {
				present = false
			}
		}
		fmt.Fprintf(h, "%s:%t:", filepath.Base(name), present) //nolint:errcheck // a hash write never fails
		if present {
			f, err := os.Open(name)
			if err != nil {
				return "", err
			}
			_, err = io.Copy(h, f)
			closeErr := f.Close()
			if err != nil {
				return "", err
			}
			if closeErr != nil {
				return "", closeErr
			}
		}
	}
	for _, name := range []string{path + "-shm", path + "-journal"} {
		if _, err := regularFile(name); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// tempDatabase reserves a private SQLite snapshot path in the data directory.
func tempDatabase(dir, pattern string) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		os.Remove(name) //nolint:errcheck // best-effort cleanup of the partial file; the first error is returned
		return "", err
	}
	return name, nil
}

// sqliteURI escapes special characters in an absolute filesystem path.
func sqliteURI(path string) string { return (&url.URL{Scheme: "file", Path: path}).String() }

// openExisting opens an existing regular database without implicit creation.
func openExisting(path string) (*sql.DB, error) {
	present, err := regularFile(path)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, fmt.Errorf("database missing: %s", path)
	}
	// SQLite URI path escaping is needed for directories containing '?' or '#'.
	uri := sqliteURI(path) + "?mode=rw&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// schemaVersion checks the migration history without changing an existing database. It accepts the
// upgradeable versions 1 and 2 and the marked schemas up to the current one.
func schemaVersion(db *sql.DB) (int, error) {
	var version int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version_id),0) FROM goose_db_version WHERE is_applied=1`).Scan(&version); err != nil {
		return 0, fmt.Errorf("invalid migration history: %w", err)
	}
	if version >= 3 {
		var mark int
		if err := db.QueryRow(`PRAGMA application_id`).Scan(&mark); err != nil {
			return 0, fmt.Errorf("read schema mark: %w", err)
		}
		if mark != consolidatedApplicationID {
			return 0, fmt.Errorf("unsupported schema version %d: %w", version, errDevelopmentSchema)
		}
	}
	if version < 1 || version > currentSchemaVersion {
		return 0, fmt.Errorf("unsupported schema version %d", version)
	}
	return version, nil
}

// refuseUnsupported reads the version of an existing database through a read-only connection, which never
// checkpoints its WAL, so a refused database keeps its bytes. A database left with a hot rollback journal
// cannot be read that way: SQLite recovers it on the next writable open, and the version is checked again.
func refuseUnsupported(path string) error {
	db, err := sql.Open("sqlite", sqliteURI(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = schemaVersion(db)
	var sqliteErr *sqlitedriver.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlitecodes.SQLITE_READONLY_ROLLBACK {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// migrateDatabase applies the pending migrations, each in its own transaction with foreign keys enforced.
func migrateDatabase(db *sql.DB) error {
	goose.SetBaseFS(migrationFiles)
	if err := goose.SetDialect("sqlite3"); err != nil {
		return err
	}
	return goose.UpTo(db, ".", currentSchemaVersion)
}

// checkIntegrity verifies SQLite pages and referential integrity.
func checkIntegrity(db *sql.DB) error {
	var result string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&result); err != nil || result != "ok" {
		return fmt.Errorf("SQLite integrity check failed: %s %v", result, err) //nolint:errorlint // err is nil when the check itself reports damage, and %w cannot format nil
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("SQLite foreign key check failed")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return nil
}

// checkDatabase refuses corruption, broken references and incomplete supported layouts.
func checkDatabase(db *sql.DB) error {
	if err := checkIntegrity(db); err != nil {
		return err
	}
	version, err := schemaVersion(db)
	if err != nil {
		return err
	}
	if version < 3 {
		return fmt.Errorf("schema version %d is not a supported consolidated schema", version)
	}
	if err := validateSchemaLayout(db, version); err != nil {
		return err
	}
	// Every account owns exactly one profile; the layout already makes the owner unique.
	var invalid int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM listening_profiles WHERE user_id IS NULL)+(SELECT COUNT(*) FROM users u WHERE NOT EXISTS(SELECT 1 FROM listening_profiles p WHERE p.user_id=u.id))`).Scan(&invalid); err != nil {
		return err
	}
	if invalid != 0 {
		return errors.New("incompatible account/profile cardinality")
	}
	return nil
}

// bootstrap serializes selection and publishes only fully prepared databases.
// bootstrapPhase marks the boundaries of the migration phases. Production keeps
// it a no-op; recovery tests replace it to inject failures or to terminate the
// process at each boundary (see bootstrap_recovery_test.go, ISSUE-064).
var bootstrapPhase = func(phase string) error { return nil }

// upgradeLogger returns the logger used for the schema upgrade notice (ISSUE-362). Tests replace it to
// capture the line without touching the global logger or the real configuration.
var upgradeLogger = func() *zerolog.Logger { return logger.Get() }

// announceUpgrade logs one highlighted warning when an existing database is about to be migrated: the
// current and target schema versions and where the pre-upgrade copy was saved (ISSUE-362). It is called
// only on that path, so fresh and already-current databases print nothing.
func announceUpgrade(from, to int, backup string) {
	upgradeLogger().Warn().
		Int("from_version", from).
		Int("to_version", to).
		Str("backup", backup).
		Msgf("DATABASE UPGRADE: migrating the existing database from schema version %d to %d; a copy of the previous state was saved at %s", from, to, backup)
}

func bootstrap(dir string, allowCreate bool) (string, error) {
	// Normalize relative configuration paths before constructing SQLite URIs.
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	dir = absolute
	lockPath := filepath.Join(dir, ".tunetrail-db.lock")
	fd, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return "", err
	}
	lock := os.NewFile(uintptr(fd), lockPath)
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("unsafe database lock")
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		return "", err
	}
	defer syscall.Flock(fd, syscall.LOCK_UN) //nolint:errcheck // closing the file also releases the lock
	if err := bootstrapPhase("locked"); err != nil {
		return "", err
	}
	source := filepath.Join(dir, "koito.db")
	target := filepath.Join(dir, "tunetrail.db")
	old, err := regularFile(source)
	if err != nil {
		return "", err
	}
	current, err := regularFile(target)
	if err != nil {
		return "", err
	}
	for _, p := range []string{target + "-wal", target + "-shm", target + "-journal"} {
		exists, err := regularFile(p)
		if err != nil {
			return "", err
		}
		// Orphaned sidecars could be replayed onto a newly published database.
		if exists && !current {
			return "", fmt.Errorf("orphaned database sidecar %s; stop and inspect", p)
		}
	}
	if current {
		if err := refuseUnsupported(target); err != nil {
			return "", err
		}
		db, err := openExisting(target)
		if err != nil {
			return "", err
		}
		defer db.Close()
		version, err := schemaVersion(db)
		if err != nil {
			return "", err
		}
		if old {
			var stored, backup string
			err := db.QueryRow(`SELECT source_digest, backup_name FROM tunetrail_migration WHERE id=1`).Scan(&stored, &backup)
			if err != nil || filepath.Base(backup) != backup || !strings.HasPrefix(backup, "koito.db.pre-tunetrail-") {
				return "", errors.New("conflicting databases: cannot prove legacy migration; stop and inspect both databases")
			}
			if ok, err := regularFile(filepath.Join(dir, backup)); err != nil || !ok {
				return "", errors.New("legacy migration backup missing or unsafe")
			}
			digest, err := legacyDigest(source)
			if err != nil {
				return "", err
			}
			if digest != stored {
				return "", errors.New("legacy database changed after migration; stop and reconcile both databases")
			}
		}
		// Validate the source before backup or migration can hide an incomplete v3.
		if version >= 3 {
			if err := checkDatabase(db); err != nil {
				return "", err
			}
		}
		if version < currentSchemaVersion {
			backup, err := backupBeforeUpgrade(context.Background(), db, target, version)
			if err != nil {
				return "", err
			}
			if backup == "" {
				return "", errors.New("existing database did not produce a backup")
			}
			// Validate and synchronize the backup before mutating the existing database.
			saved, err := openExisting(backup)
			if err != nil {
				return "", err
			}
			err = checkIntegrity(saved)
			if err == nil {
				_, err = schemaVersion(saved)
			}
			closeErr := saved.Close()
			if err != nil {
				return "", fmt.Errorf("backup validation: %w", err)
			}
			if closeErr != nil {
				return "", closeErr
			}
			f, err := os.OpenFile(backup, os.O_RDWR, 0)
			if err != nil {
				return "", err
			}
			err = f.Sync()
			f.Close()
			if err != nil {
				return "", err
			}
			d, err := os.Open(dir)
			if err != nil {
				return "", err
			}
			err = d.Sync()
			d.Close()
			if err != nil {
				return "", err
			}
			if err := bootstrapPhase("inplace-backup-synced"); err != nil {
				return "", err
			}
			announceUpgrade(version, currentSchemaVersion, backup)
			if err := migrateDatabase(db); err != nil {
				return "", err
			}
			if err := bootstrapPhase("inplace-migrated"); err != nil {
				return "", err
			}
		}
		if err := checkDatabase(db); err != nil {
			return "", err
		}
		return target, nil
	}
	if !old && !allowCreate {
		return "", errors.New("no database exists; refusing to create one for password reset")
	}
	var backup, digest string
	if old {
		before, err := legacyDigest(source)
		if err != nil {
			return "", err
		}
		// A read-only SQLite connection sees committed WAL without checkpointing it.
		uri := sqliteURI(source) + "?mode=ro&_pragma=busy_timeout(5000)"
		src, err := sql.Open("sqlite", uri)
		if err != nil {
			return "", err
		}
		src.SetMaxOpenConns(1)
		version, err := schemaVersion(src)
		if err != nil {
			src.Close()
			return "", fmt.Errorf("%s: %w", source, err)
		}
		if version != 2 {
			src.Close()
			return "", fmt.Errorf("unsupported legacy schema version %d", version)
		}
		backup, err = tempDatabase(dir, "koito.db.pre-tunetrail-*.bak")
		if err != nil {
			src.Close()
			return "", err
		}
		if _, err = src.Exec(`VACUUM INTO ?`, backup); err != nil {
			src.Close()
			os.Remove(backup) //nolint:errcheck // best-effort cleanup of the partial file; the first error is returned
			return "", err
		}
		if err = src.Close(); err != nil {
			return "", err
		}
		if err = bootstrapPhase("backup-written"); err != nil {
			return "", err
		}
		digest, err = legacyDigest(source)
		if err != nil {
			return "", err
		}
		if before != digest {
			return "", errors.New("legacy database changed during backup; stop the old service and retry")
		}
		f, err := os.OpenFile(backup, os.O_RDWR, 0)
		if err != nil {
			return "", err
		}
		err = f.Sync()
		f.Close()
		if err != nil {
			return "", err
		}
		if err = bootstrapPhase("backup-synced"); err != nil {
			return "", err
		}
	}
	tmp, err := tempDatabase(dir, ".tunetrail-migrate-*.db")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	if old {
		b, err := openExisting(backup)
		if err != nil {
			return "", err
		}
		// Verify the retained snapshot before using it as a restoration source.
		if err = checkIntegrity(b); err != nil {
			b.Close()
			return "", fmt.Errorf("backup validation: %w", err)
		}
		_, err = b.Exec(`VACUUM INTO ?`, tmp)
		b.Close()
		if err != nil {
			return "", err
		}
		if err = bootstrapPhase("temp-copied"); err != nil {
			return "", err
		}
	}
	db, err := openExisting(tmp)
	if err != nil {
		return "", err
	}
	err = migrateDatabase(db)
	if err == nil {
		err = bootstrapPhase("temp-migrated")
	}
	if err != nil {
		db.Close()
		return "", err
	}
	if old {
		_, err = db.Exec(`CREATE TABLE tunetrail_migration (id INTEGER PRIMARY KEY CHECK (id=1), source_digest TEXT NOT NULL, backup_name TEXT NOT NULL); INSERT INTO tunetrail_migration VALUES (1, ?, ?)`, digest, filepath.Base(backup))
		if err == nil {
			err = bootstrapPhase("marker-written")
		}
		if err != nil {
			db.Close()
			return "", err
		}
	}
	if err = checkDatabase(db); err != nil {
		db.Close()
		return "", err
	}
	if err = db.Close(); err != nil {
		return "", err
	}
	f, err := os.OpenFile(tmp, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	err = f.Sync()
	f.Close()
	if err != nil {
		return "", err
	}
	if err = bootstrapPhase("temp-synced"); err != nil {
		return "", err
	}
	if err = os.Link(tmp, target); err != nil {
		return "", fmt.Errorf("publish database without overwrite: %w", err)
	}
	if err = bootstrapPhase("published"); err != nil {
		return "", err
	}
	d, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	err = d.Sync()
	d.Close()
	if err != nil {
		return "", err
	}
	return target, nil
}
