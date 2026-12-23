package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestDiagnosticDriver observes database errors without values or driver error messages.
func TestDiagnosticDriver(t *testing.T) {
	old := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(old) })

	store, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(t.Context()) })
	var out bytes.Buffer
	log := logger.New(&out, zerolog.TraceLevel)
	ctx, trace := logger.WithRequestSQL(t.Context(), log)
	tx, err := store.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	stmt, err := tx.PrepareContext(ctx, "SELECT ? AS fictional_password")
	require.NoError(t, err)
	for range 2 {
		var value string
		require.NoError(t, stmt.QueryRowContext(ctx, "fictional-bound-password-65").Scan(&value))
		require.Equal(t, "fictional-bound-password-65", value)
	}
	require.NoError(t, stmt.Close())
	require.NoError(t, tx.Commit())
	const failed = "SELECT json_extract(?, '$.value')"
	// The error may contain bound data on some SQLite operations; only failure counts are retained.
	_, err = store.db.ExecContext(ctx, failed, "fictional-malformed-json-65")
	require.Error(t, err)

	var version int
	require.NoError(t, store.statsConnection.QueryRowContext(ctx, "PRAGMA data_version").Scan(&version))
	trace.Log(log)
	var event struct {
		Count      int `json:"statement_count"`
		Statements []struct {
			SQL      string
			Count    int
			Failures int
		}
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &event))
	require.Equal(t, 6, event.Count)
	got := map[string][2]int{}
	for _, stmt := range event.Statements {
		got[stmt.SQL] = [2]int{stmt.Count, stmt.Failures}
	}
	require.Equal(t, map[string][2]int{"BEGIN": {1, 0}, "COMMIT": {1, 0}, "SELECT ? AS fictional_password": {2, 0},
		failed: {1, 1}, "PRAGMA data_version": {1, 0}}, got)
	require.NotContains(t, out.String(), "fictional-bound-password-65")
	require.NotContains(t, out.String(), "fictional-malformed-json-65")
}

// TestCancelledRequestSQLDriver keeps the ID and executed SQL when SQLite is interrupted.
func TestCancelledRequestSQLDriver(t *testing.T) {
	old := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(old) })
	store, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(t.Context()) })
	var out bytes.Buffer
	log := logger.New(&out, zerolog.TraceLevel)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const slow = "WITH RECURSIVE count65(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM count65 WHERE n<100000000) SELECT sum(n) FROM count65"
	handler := middleware.WithRequestID(middleware.Logger(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := store.db.Conn(r.Context())
		require.NoError(t, err)
		// The recursive statement runs until the request context interrupts SQLite.
		timer := time.AfterFunc(25*time.Millisecond, cancel)
		defer timer.Stop()
		var sum int
		require.Error(t, conn.QueryRowContext(r.Context(), slow).Scan(&sum))
		require.ErrorIs(t, r.Context().Err(), context.Canceled)
		require.NoError(t, conn.Close())
		w.WriteHeader(http.StatusServiceUnavailable)
	})))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/apis/cancelled", nil))
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	var event struct {
		ID         string `json:"request_id"`
		Message    string
		Statements []struct {
			SQL      string
			Failures int
		}
	}
	lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n"))
	require.Len(t, lines, 2)
	require.NoError(t, json.Unmarshal(lines[0], &event))
	require.Equal(t, response.Header().Get("X-Request-ID"), event.ID)
	require.Equal(t, "request_sql", event.Message)
	require.Len(t, event.Statements, 1)
	require.Equal(t, slow, event.Statements[0].SQL)
	require.Equal(t, 1, event.Statements[0].Failures)
}

// TestConcurrentDiagnosticSQL keeps statements tied to the context, even on a shared pool.
func TestConcurrentDiagnosticSQL(t *testing.T) {
	old := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(old) })
	store, err := NewInMemory()
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(t.Context()) })
	queries := []string{"SELECT ? AS request_one", "SELECT ? AS request_two"}
	var first, second sync.WaitGroup
	first.Add(len(queries))
	for i, query := range queries {
		second.Go(func() {
			var out bytes.Buffer
			log := logger.New(&out, zerolog.TraceLevel)
			ctx, trace := logger.WithRequestSQL(t.Context(), log)
			// Keep both request contexts active while the same pool executes their SQL.
			first.Done()
			first.Wait()
			var result int
			if err := store.db.QueryRowContext(ctx, query, i).Scan(&result); err != nil || result != i {
				t.Errorf("select returned %d, %v", result, err)
				return
			}
			trace.Log(log)
			if !bytes.Contains(out.Bytes(), []byte(query)) || bytes.Contains(out.Bytes(), []byte(queries[1-i])) {
				t.Errorf("unexpected SQL attribution for request %d: %s", i, out.String())
			}
		})
	}
	second.Wait()
}

// TestDiagnosticDriverRaw checks the Raw capabilities used by the store and the driver contract.
func TestDiagnosticDriverRaw(t *testing.T) {
	dsn := memoryDSN()
	plain, err := sql.Open("sqlite", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, plain.Close()) })
	wrapped, err := openObserved(dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, wrapped.Close()) })
	for _, pool := range []*sql.DB{plain, wrapped} {
		conn, err := pool.Conn(t.Context())
		require.NoError(t, err)
		require.NoError(t, conn.Raw(func(raw any) error {
			require.Implements(t, (*diagnosticConnInterfaces)(nil), raw)
			return nil
		}))
		require.ErrorIs(t, conn.Raw(func(any) error { return driver.ErrBadConn }), driver.ErrBadConn)
	}
}
