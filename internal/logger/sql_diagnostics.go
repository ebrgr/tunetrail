package logger

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

type requestKey struct{}
type workerKey struct{}

// SQLDebugEnabled reports whether worker counters, published at debug, need SQL to be observed.
func SQLDebugEnabled() bool { return zerolog.GlobalLevel() <= zerolog.DebugLevel }

const (
	maxStatements = 8
	maxTextBytes  = 4096
)

type statement struct {
	SQL      string        `json:"sql"`
	Count    int           `json:"count"`
	TotalNS  time.Duration `json:"total_ns"`
	Failures int           `json:"failures,omitempty"`
}

// RequestSQL owns the statements for one HTTP request.
type RequestSQL struct {
	mu     sync.Mutex
	closed bool
	count  int
	bySQL  map[string]statement
}

// requestSQLEnabled keeps statement text and timing out of debug: they need the trace level (#65).
func requestSQLEnabled() bool { return zerolog.GlobalLevel() <= zerolog.TraceLevel }

// WithRequestSQL allocates a collector only when the request logger can emit it.
func WithRequestSQL(ctx context.Context, log *zerolog.Logger) (context.Context, *RequestSQL) {
	if !requestSQLEnabled() || log.GetLevel() > zerolog.TraceLevel {
		return ctx, nil
	}
	request := &RequestSQL{}
	return context.WithValue(ctx, requestKey{}, request), request
}

// SQLScope returns the current request or worker sink without allocating on the disabled path.
func SQLScope(ctx context.Context) (*RequestSQL, *Worker) {
	if !SQLDebugEnabled() {
		return nil, nil
	}
	if request, ok := ctx.Value(requestKey{}).(*RequestSQL); ok {
		return request, nil
	}
	worker, _ := ctx.Value(workerKey{}).(*Worker)
	return nil, worker
}

// RecordSQL accounts for one execution without accepting arguments or error text.
func RecordSQL(request *RequestSQL, worker *Worker, query string, elapsed time.Duration, failed bool) {
	if request == nil {
		worker.mu.Lock()
		worker.counts.Statements++
		worker.mu.Unlock()
		return
	}
	request.mu.Lock()
	defer request.mu.Unlock()
	if request.closed {
		return
	}
	request.count++
	// Oversize statements are counted as omitted, never logged as incomplete SQL.
	if len(query) > maxTextBytes {
		return
	}
	if request.bySQL == nil {
		request.bySQL = make(map[string]statement)
	}
	entry := request.bySQL[query]
	entry.SQL = query
	entry.Count++
	entry.TotalNS += elapsed
	if failed {
		entry.Failures++
	}
	request.bySQL[query] = entry
}

// Log closes the collector and emits one bounded event for requests that ran SQL.
func (r *RequestSQL) Log(log *zerolog.Logger) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.closed = true
	count, grouped := r.count, r.bySQL
	r.bySQL = nil
	r.mu.Unlock()
	if count == 0 {
		return
	}

	event := log.Trace()
	if !event.Enabled() {
		return
	}
	statements := make([]statement, 0, len(grouped))
	for _, entry := range grouped {
		statements = append(statements, entry)
	}
	sort.Slice(statements, func(i, j int) bool {
		if statements[i].TotalNS == statements[j].TotalNS {
			return statements[i].SQL < statements[j].SQL
		}
		return statements[i].TotalNS > statements[j].TotalNS
	})
	statements = statements[:min(maxStatements, len(statements))]
	omitted := count
	for _, entry := range statements {
		omitted -= entry.Count
	}
	event.Int("statement_count", count).Int("omitted", omitted).Interface("statements", statements).Msg("request_sql")
}
