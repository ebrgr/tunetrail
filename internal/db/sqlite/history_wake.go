package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"sync"
	"time"

	enrichtypes "github.com/ebrgr/tunetrail/internal/enrichment/types"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

// historyWrites holds row IDs only until the idle worker can check their committed class.
// Bound both the connection-local transaction and the backlog of coalesced commits.
type historyWrites struct {
	Jobs, Listens    []int64
	rescan, overflow bool
}

func (h *historyWrites) observe(c sqlite.SQLitePreUpdateData) {
	// Deletes can remove coverage. A provider change can make old listens eligible.
	if h.rescan {
		return
	}
	switch c.TableName {
	case "enrichment_providers":
		h.rescan = true
	case "relay_destinations":
		// Generation, configuration version, approval and pause fields can change relay eligibility.
		// Ignore delivery counters and leases (columns in schema 003).
		var old, next [13]any // Stop at URL, before the token.
		if c.Op != sqlitecodes.SQLITE_UPDATE || c.Count() < len(old) || c.Old(old[:]...) != nil || c.New(next[:]...) != nil {
			h.rescan = true
		} else if old[12] == enrichtypes.ListenBrainzBase || next[12] == enrichtypes.ListenBrainzBase {
			h.rescan = !reflect.DeepEqual(old[1:3], next[1:3]) || !reflect.DeepEqual(old[4:6], next[4:6]) || !reflect.DeepEqual(old[11:], next[11:])
		}
	case "enrichment_jobs", "listens":
		if c.Op == sqlitecodes.SQLITE_DELETE {
			h.rescan = c.TableName == "enrichment_jobs"
		} else if len(h.Jobs)+len(h.Listens) >= maxHistoryWrites {
			// Stop collecting IDs, but keep observing explicit invalidations.
			h.overflow = true
		} else if c.TableName == "listens" {
			h.Listens = append(h.Listens, c.NewRowID)
		} else {
			h.Jobs = append(h.Jobs, c.NewRowID)
		}
	}
}

const maxHistoryWrites = 1024

type historySignal struct {
	mu      sync.Mutex
	pending historyWrites
	signal  *workSignal
}

// publish keeps the hints and their visibility barrier together, even with a full channel.
func (h *historySignal) publish(w historyWrites) {
	if !w.rescan && !w.overflow && len(w.Jobs)+len(w.Listens) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	p := &h.pending
	// Explicit invalidation takes precedence regardless of commit order.
	if p.rescan || w.rescan {
		*p = historyWrites{rescan: true}
	} else if p.overflow || w.overflow || len(p.Jobs)+len(p.Listens)+len(w.Jobs)+len(w.Listens) > maxHistoryWrites {
		*p = historyWrites{overflow: true}
	} else {
		p.Jobs = append(p.Jobs, w.Jobs...)
		p.Listens = append(p.Listens, w.Listens...)
	}
	h.signal.raise()
}

// Drive both probes from the bounded batch, even when most jobs are live.
// A disabled job can uncover an occurrence regardless of the job's class.
const historyChangesSQL = `SELECT coalesce(max(e.source_type='enrichment-history'),0),coalesce(max(j.state='disabled'),0) OR EXISTS(
   SELECT 1 FROM json_each(?1,'$.Listens') ids CROSS JOIN listens l ON l.rowid=ids.value
   WHERE NOT EXISTS(SELECT 1 FROM ingest_events e INDEXED BY idx_ingest_occurrence JOIN enrichment_jobs j USING(receipt_id)
     WHERE e.profile_id=l.profile_id AND e.occurrence_id=l.track_id AND j.state<>'disabled')
  ) FROM json_each(?1,'$.Jobs') ids CROSS JOIN enrichment_jobs j ON j.rowid=ids.value
   CROSS JOIN ingest_events e ON e.receipt_id=j.receipt_id
`

// HistoricalEnrichmentChanged checks only the rows behind a wake. Take the batch
// before settling: a concurrent commit either joins this barrier or keeps its own wake.
// Unknown changes and failed reads fall back to a normal step, including its error handling.
func (s *Sqlite) HistoricalEnrichmentChanged(ctx context.Context) bool {
	if s.changes == nil {
		return true
	}
	h := &s.changes.history
	h.mu.Lock()
	w := h.pending
	h.pending = historyWrites{}
	h.mu.Unlock()
	if !s.enrichmentHistory.Load() {
		return false
	}
	// Overflow forces a normal step, preserving the scan cursor and cooldown.
	if w.overflow {
		return true
	}
	if !w.rescan && len(w.Jobs)+len(w.Listens) == 0 {
		return false
	}
	if !w.rescan && s.settleWork(ctx, historyTopic) == nil {
		// The payload contains only integer row IDs. Check coverage with the same index as historyScan.
		data, err := json.Marshal(w)
		var historical, uncovered bool
		if err == nil && s.db.QueryRowContext(ctx, historyChangesSQL, string(data)).Scan(&historical, &uncovered) == nil && !uncovered {
			return historical
		}
	}
	// A newly eligible occurrence may precede the cursor or follow a recent empty scan. The album
	// being admitted is kept: finishing it first loses nothing (#85).
	s.historyMu.Lock()
	s.historyProfile, s.historyOccurrence = 0, 0
	s.historyScanAfter = time.Time{}
	s.historyMu.Unlock()
	return true
}

const historyDeadline = `SELECT (SELECT min(due) FROM (
 SELECT min(j.lease_until) AS due FROM enrichment_jobs j WHERE j.state='working' AND j.lease_until>?1` + claimClassHistory + `
 UNION ALL SELECT min(j.lease_until) FROM enrichment_jobs j WHERE j.state='found' AND j.lease='metadata-retry' AND j.attempts<6 AND j.lease_until>?1` + claimClassHistory + `
 UNION ALL SELECT min(at) FROM (SELECT max(r.finished_at+` + enrichmentRetryDelay + `,coalesce(j.lease_until,0)) AS at
 FROM enrichment_provider_runs r JOIN enrichment_jobs j USING(receipt_id)
 WHERE r.state='failed' AND j.state IN ('failed','found') AND j.attempts<6` + claimClassHistory + `) WHERE at>?1
 )), (SELECT min(paused_until) FROM relay_destinations WHERE awaiting_approval=0 AND token<>'' AND url=?2 AND paused_until>?1)`

// NextHistoricalEnrichmentWork excludes live deadlines. Recovery remains due even during a
// retry pause. A pause that ended during the empty step needs an immediate second look.
func (s *Sqlite) NextHistoricalEnrichmentWork(ctx context.Context, after time.Time) (time.Time, error) {
	if !s.enrichmentHistory.Load() {
		return time.Time{}, nil
	}
	var due, relay sql.NullInt64
	err := s.db.QueryRowContext(ctx, historyDeadline, after.Unix(), enrichtypes.ListenBrainzBase).Scan(&due, &relay)
	if err != nil {
		return time.Time{}, err
	}
	var next time.Time
	if due.Valid {
		next = time.Unix(due.Int64, 0)
	}
	// Relay eligibility can return before a previous empty scan expires.
	if relay.Valid {
		resume := time.Unix(relay.Int64, 0)
		s.historyMu.Lock()
		if s.historyScanAfter.After(resume) {
			s.historyScanAfter = resume
		}
		s.historyMu.Unlock()
		if next.IsZero() || resume.Before(next) {
			next = resume
		}
	}
	if pause := s.retryPause(); pause.After(after) && (next.IsZero() || pause.Before(next)) {
		return pause, nil
	}
	return next, nil
}
