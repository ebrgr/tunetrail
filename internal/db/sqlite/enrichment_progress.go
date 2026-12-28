package sqlite

import (
	"context"

	"github.com/ebrgr/tunetrail/internal/db"
)

// ISSUE-377: enrichmentProgressTotalsSQL pins idx_ingest_occurrence on the ingest_events join. Without it the planner
// picks idx_ingest_profile_time and rescans every event of the profile once per distinct track.
// The results are identical; only the access path changes (no schema change).
const enrichmentProgressTotalsSQL = `WITH work AS (
 SELECT l.track_id,
 max(j.state IN ('found','absent','ambiguous')) AS completed,
 max(j.state='working') AS working,
 max(j.state='failed' OR j.lease='metadata-retry' OR EXISTS(SELECT 1 FROM enrichment_provider_runs r WHERE r.receipt_id=j.receipt_id AND r.state='failed')) AS failed
 FROM (SELECT DISTINCT track_id FROM listens WHERE profile_id=?1) l
 LEFT JOIN ingest_events e INDEXED BY idx_ingest_occurrence ON e.profile_id=?1 AND e.occurrence_id=l.track_id
 LEFT JOIN enrichment_jobs j ON j.receipt_id=e.receipt_id GROUP BY l.track_id)
 SELECT count(*),coalesce(sum(completed=1 AND working IS NOT 1 AND failed IS NOT 1),0),
 coalesce(sum(working=1),0),
 coalesce(sum(working IS NOT 1 AND failed=1),0)
 FROM work`

// ISSUE-395: failures per provider come from one grouped read, driven by the runs through
// CROSS JOIN so that the profile's events are not rescanned.
// EnrichmentProgress reads only the selected profile; idle statistics never acquire the writer lock.
func (s *Sqlite) EnrichmentProgress(ctx context.Context, profile int32) (db.EnrichmentProgress, error) {
	p := db.EnrichmentProgress{Paused: !s.enrichmentHistory.Load()}
	err := s.db.QueryRowContext(ctx, enrichmentProgressTotalsSQL, profile).Scan(&p.Total, &p.Completed, &p.Working, &p.Failed)
	if err != nil {
		return p, err
	}
	p.Pending = p.Total - p.Completed - p.Working - p.Failed
	// A working historical call may be waiting for the provider budget. Failed includes jobs whose
	// retries are exhausted, so its label promises none (ISSUE-397).
	p.Waiting = 0
	rows, err := s.db.QueryContext(ctx, `SELECT p.id,p.enabled,p.available,
 coalesce(f.n,0) FROM enrichment_providers p
 LEFT JOIN (SELECT r.provider,count(DISTINCT e.occurrence_id) n FROM enrichment_provider_runs r CROSS JOIN ingest_events e USING(receipt_id)
 WHERE r.state='failed' AND e.profile_id=? GROUP BY r.provider) f ON f.provider=p.id ORDER BY priority,id`, profile)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	s.enrichmentMu.RLock()
	defer s.enrichmentMu.RUnlock()
	for rows.Next() {
		var v db.EnrichmentProviderProgress
		if err := rows.Scan(&v.ID, &v.Enabled, &v.Available, &v.Failed); err != nil {
			return p, err
		}
		v.Waiting = s.enrichmentWaiting[profile][v.ID] > 0
		if v.Waiting {
			p.Waiting += int64(s.enrichmentWaiting[profile][v.ID])
		}
		v.Name = s.enrichmentSourceLabels[v.ID]
		if name := absenceSourceNames[v.Name]; name != "" {
			v.Name = name
		}
		if v.Name == "" {
			v.Name = v.ID
		}
		p.Providers = append(p.Providers, v)
	}
	// Processing and budget waits partition the active distinct occurrences.
	p.Waiting = min(p.Waiting, p.Working)
	p.Working -= p.Waiting
	return p, rows.Err()
}
