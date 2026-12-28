package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	migrations_sqlite "github.com/ebrgr/tunetrail/db/migrations_sqlite"
	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	sqlitedriver "modernc.org/sqlite"
)

// In-memory databases back the tests only; production opens database files and never reaches this.

// memoryMu serializes the creation of in-memory databases: goose keeps its settings in package
// globals and the first caller builds the template that the others copy.
var memoryMu sync.Mutex

// memoryTemplate is one database migrated to the current schema, kept open until the process ends,
// so that a test binary pays for the migrations once instead of once per database.
var memoryTemplate struct {
	db  *sql.DB
	dsn string
}

// memoryDSN names a new in-memory database. The unique shared-cache name keeps parallel tests
// apart while letting the same database survive a reconnection inside one sql.DB.
func memoryDSN() string {
	return fmt.Sprintf("file:%s?mode=memory&cache=shared&_pragma=foreign_keys(ON)", uuid.New().String())
}

// openMemory opens an empty in-memory database limited to one connection, which keeps it alive.
// Use the observed pool so tests exercise the production driver path.
// Concurrent callers must hold memoryMu.
func openMemory(dsn string) (*sql.DB, error) {
	db, err := openObserved(dsn)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	// Callers may drive goose directly afterwards, so its globals are set even when copying.
	goose.SetBaseFS(migrations_sqlite.Files)
	goose.SetDialect("sqlite3") //nolint:errcheck // it fails only for an unknown dialect name
	return db, nil
}

// migrateMemory runs the real migrations on an in-memory database.
func migrateMemory(db *sql.DB) error {
	if err := goose.UpTo(db, ".", currentSchemaVersion); err != nil {
		return fmt.Errorf("goose: %w", err)
	}
	return nil
}

// copyMemoryTemplate fills an empty database with the migrated template through SQLite's backup
// API, then draws its own archive identity: the schema migration creates a random one per database.
// Concurrent callers must hold memoryMu.
func copyMemoryTemplate(ctx context.Context, dst *sql.DB) error {
	if memoryTemplate.db == nil {
		dsn := memoryDSN()
		template, err := openMemory(dsn)
		if err != nil {
			return fmt.Errorf("template: %w", err)
		}
		if err := migrateMemory(template); err != nil {
			template.Close()
			return fmt.Errorf("template: %w", err)
		}
		memoryTemplate.db, memoryTemplate.dsn = template, dsn
	}
	conn, err := dst.Conn(ctx)
	if err != nil {
		return fmt.Errorf("copy connection: %w", err)
	}
	defer conn.Close()
	err = conn.Raw(func(raw any) error {
		restorer, ok := raw.(interface {
			NewRestore(string) (*sqlitedriver.Backup, error)
		})
		if !ok {
			return errors.New("driver cannot restore a backup")
		}
		backup, err := restorer.NewRestore(memoryTemplate.dsn)
		if err != nil {
			return err
		}
		// A negative page count copies the whole database in one step.
		more, stepErr := backup.Step(-1)
		if stepErr == nil && more {
			stepErr = errors.New("incomplete copy")
		}
		return errors.Join(stepErr, backup.Finish())
	})
	if err != nil {
		return fmt.Errorf("copy template: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE archive_identity SET namespace=lower(hex(randomblob(16)))`); err != nil {
		return fmt.Errorf("copy identity: %w", err)
	}
	return nil
}
