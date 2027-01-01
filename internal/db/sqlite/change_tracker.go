package sqlite

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"

	"modernc.org/sqlite"
)

// ISSUE-395: PRAGMA data_version moves on every commit, so relay deliveries, sessions and
// enrichment bookkeeping used to discard every cached summary. The tracker counts only the
// commits that can change what listening pages show.

// unrelatedTables never feed the cached charts, statistics, awards, rediscovery or the Home
// aggregates kept by reuseCache (#56). Any table
// that is not listed here invalidates, so a new table fails on the safe side.
var unrelatedTables = map[string]bool{
	"account_tokens": true, "api_keys": true, "enrichment_absences": true, "enrichment_jobs": true,
	"enrichment_provider_runs": true, "enrichment_providers": true, "identity_absences": true,
	"ingest_inbox_daily": true, "ingest_source_summary": true, "metadata_retries": true, "outbox": true,
	"profile_achievements": true, "profile_certifications": true, "relay_allowlist": true,
	"relay_destinations": true, "sessions": true,
}

// changeTracker is shared by every connection opened on one data source.
type changeTracker struct {
	stores int // guarded by changeTrackersMu

	// commits counts every commit; generation only the ones that wrote a related table.
	commits, generation atomic.Int64
	unsettled           atomic.Int64
	artistAliases       atomic.Uint64
	// Commit signals wake the background workers that can have new work.
	relay, enrichment, identityRecheck, ingest *workSignal
	history                                    historySignal

	mu                       sync.Mutex
	seenCommits, seenVersion int64
}

var (
	changeTrackers   sync.Map   // data source name -> *changeTracker, read by connection hooks
	changeTrackersMu sync.Mutex // serializes store ownership changes
)

// init installs the write observers before any database is opened. The hooks see the writes of
// this process only; the observer connection still reports writers from outside it.
func init() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
		value, ok := changeTrackers.Load(dsn)
		hooks, hookable := conn.(sqlite.HookRegisterer)
		if !ok || !hookable {
			return nil
		}
		tracker := value.(*changeTracker)
		// SQLite calls the three hooks on the goroutine that owns the connection.
		related := false
		var work workTopic
		var history historyWrites
		hooks.RegisterPreUpdateHook(func(change sqlite.SQLitePreUpdateData) {
			// PRAGMA data_version cannot see alias edits by the connection doing the lookup.
			if change.TableName == "artist_aliases" {
				tracker.artistAliases.Add(1)
			}
			related = related || !unrelatedTables[change.TableName]
			work |= workTables[change.TableName]
			if work&identityRecheckTopic == 0 && affectsPendingIdentity(change) {
				work |= identityRecheckTopic
			}
			history.observe(change)
		})
		hooks.RegisterCommitHook(func() int32 {
			// The commit count moves first: see settledGeneration.
			tracker.commits.Add(1)
			if related {
				tracker.generation.Add(1)
				related = false
			}
			if work&relayTopic != 0 {
				tracker.relay.raise()
			}
			if work&enrichmentTopic != 0 {
				tracker.enrichment.raise()
			}
			if work&identityRecheckTopic != 0 {
				tracker.identityRecheck.raise()
			}
			// Receipt admission, retries and decisions share the same topic.
			if work&ingestTopic != 0 {
				tracker.ingest.raise()
			}
			tracker.history.publish(history)
			history = historyWrites{}
			work = 0
			return 0
		})
		hooks.RegisterRollbackHook(func() { related, work, history = false, 0, historyWrites{} })
		return nil
	})
}

// trackChanges makes the tracker available to connection hooks. Store ownership is counted
// separately, so test fixtures can install hooks before handing a pool to newStatsStore.
func trackChanges(dsn string) *changeTracker {
	value, _ := changeTrackers.LoadOrStore(dsn, &changeTracker{
		relay:           newWorkSignal(1),
		enrichment:      newWorkSignal(1),
		identityRecheck: newWorkSignal(1),
		ingest:          newWorkSignal(1),
		history:         historySignal{signal: newWorkSignal(1)},
	})
	return value.(*changeTracker)
}

// retainChangeTracker reserves the tracker before the store opens its connections.
func retainChangeTracker(dsn string) *changeTracker {
	changeTrackersMu.Lock()
	defer changeTrackersMu.Unlock()
	tracker := trackChanges(dsn)
	tracker.stores++
	return tracker
}

// release drops the registry entry once no store owns it.
func (t *changeTracker) release(dsn string) {
	changeTrackersMu.Lock()
	defer changeTrackersMu.Unlock()
	t.stores--
	if t.stores == 0 {
		changeTrackers.Delete(dsn)
	}
}

// settledGeneration returns a number that changes only when related data does. A commit hook runs
// before its commit is visible to readers, so after new commits this waits for the single writer
// lock: once it is granted, every counted commit is visible and a value computed from now on may
// be stored under the returned number. While a long write holds the lock the result is a number
// never returned before, which keeps callers from reusing or storing anything.
func (t *changeTracker) settledGeneration(ctx context.Context, observer, settler *sql.Conn) (int64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Read the generation before the commit count: a bump seen here has its commit counted below.
	generation := t.generation.Load()
	commits := t.commits.Load()
	if commits != t.seenCommits {
		if _, err := settler.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
			return -t.unsettled.Add(1), ctx.Err()
		}
		if _, err := settler.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`); err != nil {
			return 0, err
		}
	}
	var version int64
	if err := observer.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version); err != nil {
		return 0, err
	}
	// The file moved although this process committed nothing: another process wrote.
	if commits == t.seenCommits && version != t.seenVersion {
		generation = t.generation.Add(1)
	}
	t.seenCommits, t.seenVersion = commits, version
	return generation, nil
}
