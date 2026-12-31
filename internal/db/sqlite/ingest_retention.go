package sqlite

import (
	"context"
	"fmt"
	"time"
)

// observationRetention is how long a variant of a closed invalid receipt is kept.
const observationRetention = 90 * 24 * time.Hour

const purgeClosedIngestDetailsSQL = `DELETE FROM ingest_observations WHERE id IN (
	SELECT d.id FROM ingest_observations d
	JOIN ingest_events p ON p.profile_id=d.profile_id AND p.receipt_id=d.receipt_id
	WHERE d.protected=0 AND d.closed_at IS NOT NULL AND d.closed_at<=?
	  AND p.state='invalid' AND (p.lease_until IS NULL OR p.lease_until<=?)
	ORDER BY d.closed_at,d.id LIMIT ?)`

// PurgeClosedIngestDetails removes only expired, unprotected observed variants.
// The daily maintenance worker calls it one batch at a time.
// Current snapshots/evidence live in the core; open work and active leases win
// over retention. A single statement revalidates eligibility on each run.
// The invalid state alone identifies a closed invalid receipt (ISSUE-204).
func (s *Sqlite) PurgeClosedIngestDetails(ctx context.Context, now time.Time, limit int) (int64, error) {
	if limit < 1 || limit > 500 {
		return 0, fmt.Errorf("purge batch limit must be between 1 and 500")
	}
	result, err := s.db.ExecContext(ctx, purgeClosedIngestDetailsSQL, now.Add(-observationRetention).Unix(), now.Unix(), limit)
	if err != nil {
		return 0, fmt.Errorf("purge ingest observations: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count purged details: %w", err)
	}
	return count, nil
}
