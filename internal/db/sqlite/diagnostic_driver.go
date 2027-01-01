package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/ebrgr/tunetrail/internal/logger"
	modernc "modernc.org/sqlite"
)

// diagnosticConnInterfaces mirrors the capabilities of the pinned modernc connection.
// Embedding forwards the methods used by database/sql and Conn.Raw unchanged.
type diagnosticConnInterfaces interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.Execer //nolint:staticcheck // SA1019: modernc still implements it, and the wrapper hides no capability
	driver.ExecerContext
	driver.Queryer //nolint:staticcheck // SA1019: same as Execer
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
	modernc.HookRegisterer
	Serialize() ([]byte, error)
	Deserialize([]byte) error
	NewBackup(string) (*modernc.Backup, error)
	NewRestore(string) (*modernc.Backup, error)
	IsReadOnly(string) (bool, error)
	FileControlPersistWAL(string, int) (int, error)
}

type diagnosticConnector struct {
	driver driver.Driver
	dsn    string
}

// openObserved reuses the registered driver, including its native connection hooks and functions.
func openObserved(dsn string) (*sql.DB, error) {
	original, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	underlying := original.Driver()
	if err := original.Close(); err != nil {
		return nil, err
	}
	return sql.OpenDB(diagnosticConnector{driver: underlying, dsn: dsn}), nil
}

// Driver exposes the registered driver as the owner of the SQLite connection.
func (c diagnosticConnector) Driver() driver.Driver { return c.driver }

// Connect lets modernc install hooks on its own connection before wrapping it.
func (c diagnosticConnector) Connect(_ context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	native, ok := conn.(diagnosticConnInterfaces)
	if !ok {
		return nil, errors.Join(errors.New("SQLite driver capabilities changed"), conn.Close())
	}
	// A connection-local SQLite data_version is comparable only within this ID.
	return diagnosticConn{diagnosticConnInterfaces: native, id: nextDiagnosticConnID.Add(1)}, nil
}

var nextDiagnosticConnID atomic.Uint64

type diagnosticConn struct {
	diagnosticConnInterfaces
	id uint64
}

type sqlExecution struct {
	request *logger.RequestSQL
	worker  *logger.Worker
	query   string
	start   time.Time
}

// beginSQL starts a clock only for a request that needs statement durations.
func beginSQL(ctx context.Context, query string) sqlExecution {
	request, worker := logger.SQLScope(ctx)
	execution := sqlExecution{request: request, worker: worker, query: query}
	if request != nil {
		execution.start = time.Now()
	}
	return execution
}

// finish accounts for an execution, avoiding retry placeholders returned by a driver.
func (e sqlExecution) finish(err error) {
	if e.request == nil && e.worker == nil || errors.Is(err, driver.ErrSkip) {
		return
	}
	var elapsed time.Duration
	if e.request != nil {
		elapsed = time.Since(e.start)
	}
	logger.RecordSQL(e.request, e.worker, e.query, elapsed, err != nil)
}

// rows defers request accounting until all returned rows have been read or released.
func (e sqlExecution) rows(rows driver.Rows, err error) (driver.Rows, error) {
	if e.request == nil || err != nil {
		e.finish(err)
		return rows, err
	}
	return &diagnosticRows{diagnosticRowsInterfaces: rows.(diagnosticRowsInterfaces),
		execution: e, elapsed: time.Since(e.start)}, nil
}

// ExecContext observes direct execution using only the unexpanded statement.
func (c diagnosticConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if !logger.SQLDebugEnabled() {
		return c.diagnosticConnInterfaces.ExecContext(ctx, query, args)
	}
	execution := beginSQL(ctx, query)
	result, err := c.diagnosticConnInterfaces.ExecContext(ctx, query, args)
	execution.finish(err)
	return result, err
}

// QueryContext observes direct queries and keeps the original driver's row metadata.
func (c diagnosticConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !logger.SQLDebugEnabled() {
		return c.diagnosticConnInterfaces.QueryContext(ctx, query, args)
	}
	execution := beginSQL(ctx, query)
	return execution.rows(c.diagnosticConnInterfaces.QueryContext(ctx, query, args))
}

// PrepareContext retains the statement text for each later execution's own context.
func (c diagnosticConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.diagnosticConnInterfaces.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return diagnosticStmt{stmt.(diagnosticStmtInterfaces), query}, nil
}

// BeginTx measures transaction control without changing the driver's transaction or cancellation.
func (c diagnosticConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if !logger.SQLDebugEnabled() {
		return c.diagnosticConnInterfaces.BeginTx(ctx, opts)
	}
	// The server DSNs use the default deferred transaction mode.
	execution := beginSQL(ctx, "BEGIN")
	tx, err := c.diagnosticConnInterfaces.BeginTx(ctx, opts)
	execution.finish(err)
	if err != nil || execution.request == nil && execution.worker == nil {
		return tx, err
	}
	return diagnosticTx{tx, ctx}, nil
}

type diagnosticTx struct {
	driver.Tx
	ctx context.Context
}

// Commit attributes transaction completion to the context that began it.
func (t diagnosticTx) Commit() error {
	execution := beginSQL(t.ctx, "COMMIT")
	err := t.Tx.Commit()
	execution.finish(err)
	return err
}

// Rollback includes rollback requested by database/sql on cancellation.
func (t diagnosticTx) Rollback() error {
	execution := beginSQL(t.ctx, "ROLLBACK")
	err := t.Tx.Rollback()
	execution.finish(err)
	return err
}

type diagnosticStmtInterfaces interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type diagnosticStmt struct {
	diagnosticStmtInterfaces
	query string
}

// ExecContext observes executions, including reuse of a statement by different callers.
func (s diagnosticStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if !logger.SQLDebugEnabled() {
		return s.diagnosticStmtInterfaces.ExecContext(ctx, args)
	}
	execution := beginSQL(ctx, s.query)
	result, err := s.diagnosticStmtInterfaces.ExecContext(ctx, args)
	execution.finish(err)
	return result, err
}

// QueryContext observes executions and row iteration on a prepared statement.
func (s diagnosticStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if !logger.SQLDebugEnabled() {
		return s.diagnosticStmtInterfaces.QueryContext(ctx, args)
	}
	execution := beginSQL(ctx, s.query)
	return execution.rows(s.diagnosticStmtInterfaces.QueryContext(ctx, args))
}

type diagnosticRowsInterfaces interface {
	driver.Rows
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypeNullable
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

type diagnosticRows struct {
	diagnosticRowsInterfaces
	execution sqlExecution
	elapsed   time.Duration
	failed    bool
}

// Next measures driver work while advancing the cursor, excluding caller time between rows.
func (r *diagnosticRows) Next(dest []driver.Value) error {
	start := time.Now()
	err := r.diagnosticRowsInterfaces.Next(dest)
	r.elapsed += time.Since(start)
	r.failed = r.failed || err != nil && !errors.Is(err, io.EOF)
	return err
}

// Close records a completed, partially read or cancelled statement exactly once.
func (r *diagnosticRows) Close() error {
	start := time.Now()
	err := r.diagnosticRowsInterfaces.Close()
	if r.execution.request != nil {
		r.elapsed += time.Since(start)
		logger.RecordSQL(r.execution.request, nil, r.execution.query, r.elapsed, r.failed || err != nil)
		r.execution.request = nil
	}
	return err
}
