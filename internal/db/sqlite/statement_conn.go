package sqlite

import (
	"context"
	"database/sql"
)

// catalogConn is the connection that the catalog identification reads from: a *sql.Conn, or a
// statementConn when the same reads are repeated many times (#161). ExecContext is here only because
// standaloneArtist can also create the artist; the identification never asks it to.
type catalogConn interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	Raw(f func(driverConn any) error) error
}

// statementConn prepares each query text once and reuses it until Close (#161). It serves one goroutine
// and one operation with a fixed set of query texts. A text has a single SQLite cursor, so the rows of
// a query must be closed before the same text runs again.
type statementConn struct {
	*sql.Conn
	statements map[string]*sql.Stmt
}

// prepare returns the statement kept for the query, preparing it on first use.
func (c *statementConn) prepare(ctx context.Context, query string) (*sql.Stmt, error) {
	if stmt := c.statements[query]; stmt != nil {
		return stmt, nil
	}
	stmt, err := c.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	c.statements[query] = stmt
	return stmt, nil
}

// QueryContext runs the query on its kept statement.
func (c *statementConn) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	stmt, err := c.prepare(ctx, query)
	if err != nil {
		return nil, err
	}
	return stmt.QueryContext(ctx, args...)
}

// QueryRowContext runs the query on its kept statement.
func (c *statementConn) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	stmt, err := c.prepare(ctx, query)
	if err != nil {
		// Only database/sql can build a Row with an error, so the direct query reports it.
		return c.Conn.QueryRowContext(ctx, query, args...)
	}
	return stmt.QueryRowContext(ctx, args...)
}

// Close releases every statement and leaves the connection open for its owner.
func (c *statementConn) Close() {
	for _, stmt := range c.statements {
		stmt.Close()
	}
	clear(c.statements)
}
