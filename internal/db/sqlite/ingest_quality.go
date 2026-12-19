package sqlite

import (
	"context"
	"database/sql"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// Quality indicator limits (ISSUE-097). The thresholds are deliberately conservative: the
// report lists facts and never raises an alarm on plausible listening behaviour.
const (
	// qualityFutureMargin keeps a submitted time one day ahead of its receipt time from being
	// flagged: timezones and small clock drift are not suspicious.
	qualityFutureMargin = 24 * time.Hour
	// qualityStaleAfter only counts a source as quiet after a week without submissions:
	// one quiet day is normal, not a fault.
	qualityStaleAfter = 7 * 24 * time.Hour
	// qualityGapMinimumDays hides short stretches between listens, which are ordinary.
	qualityGapMinimumDays = 7
	// qualityExampleLimit bounds the displayed example rows.
	qualityExampleLimit = 5
	// qualityGroupLimit bounds the duplicate breakdown and the quiet-source list.
	qualityGroupLimit = 10
	// qualityExcludedSource keeps internal enrichment receipts out of the public indicators.
	qualityExcludedSource = "enrichment-history"
)

// qualitySecondsPerDay is one day in whole seconds, shared by the future margin and the gap size.
const qualitySecondsPerDay = int64((24 * time.Hour) / time.Second)

// Query projections for the quality report (ISSUE-097). Counts share one pass over the receipts
// and every row list is bounded; the largest-gap pass streams an indexed scan in constant memory.
const (
	qualityDurationsSQL = `SELECT COUNT(*),
		COALESCE(SUM(l.duration_played IS NULL),0),
		COALESCE(SUM(l.duration_played IS NULL AND COALESCE(t.duration,0)<=0),0)
		FROM listens l LEFT JOIN tracks t ON t.id=l.track_id
		WHERE l.profile_id=?`

	qualityReceiptCountsSQL = `SELECT COALESCE(SUM(e.time_precision='estimated'),0),
		COALESCE(SUM(e.listened_at IS NOT NULL AND e.listened_at>e.received_at+?),0),
		COALESCE(SUM(e.state='duplicate'),0)
		FROM ingest_events e
		WHERE e.profile_id=? AND e.source_type<>?`

	qualityTimesExamplesSQL = `SELECT coalesce(e.file_format,e.source_type),e.listened_at,e.received_at,e.time_precision
		FROM ingest_events e
		WHERE e.profile_id=? AND e.source_type<>?
		  AND (e.time_precision='estimated'
		    OR (e.listened_at IS NOT NULL AND e.listened_at>e.received_at+?))
		ORDER BY e.received_at DESC,e.receipt_id DESC LIMIT ?`

	qualityDuplicatesGroupsSQL = `SELECT coalesce(e.file_format,e.source_type),COUNT(*)
		FROM ingest_events e
		WHERE e.profile_id=? AND e.source_type<>? AND e.state='duplicate'
		GROUP BY coalesce(e.file_format,e.source_type)
		ORDER BY 2 DESC,1 LIMIT ?`

	qualityDuplicatesExamplesSQL = `SELECT coalesce(e.file_format,e.source_type),e.listened_at,e.received_at,e.time_precision
		FROM ingest_events e
		WHERE e.profile_id=? AND e.source_type<>? AND e.state='duplicate'
		ORDER BY e.received_at DESC,e.receipt_id DESC LIMIT ?`

	// Only sources that send on their own can go quiet: file imports are one-off and the
	// enrichment history is internal. Count and list share the filter (ISSUE-097).
	qualityStaleCountSQL = `SELECT COUNT(*)
		FROM ingest_source_summary x
		JOIN integrations i ON i.profile_id=x.profile_id AND i.id=x.source_instance_id
		WHERE x.profile_id=? AND x.received_at<=? AND i.source_type NOT IN ('file','enrichment-history')`

	qualityStaleListSQL = `SELECT coalesce(nullif(i.display_name,''),x.source_instance_id),x.source,x.client,x.received_at
		FROM ingest_source_summary x
		JOIN integrations i ON i.profile_id=x.profile_id AND i.id=x.source_instance_id
		WHERE x.profile_id=? AND x.received_at<=? AND i.source_type NOT IN ('file','enrichment-history')
		ORDER BY x.received_at ASC LIMIT ?`

	// qualityGapScanSQL feeds the streaming largest-gap pass in qualityGaps.
	qualityGapScanSQL = `SELECT listened_at FROM listens
		WHERE profile_id=? AND listened_at>=? ORDER BY listened_at`
)

// ingestQuality fills the conservative quality indicators for one authorized profile.
// All reads are aggregates or bounded lists; the example and breakdown lists only run when
// their counts are positive, so an ordinary profile pays one pass per table.
func (s *Sqlite) ingestQuality(ctx context.Context, profile int32, q *db.IngestQuality) error {
	if err := s.qualityDurations(ctx, profile, q); err != nil {
		return err
	}
	if err := s.qualityReceiptCounts(ctx, profile, q); err != nil {
		return err
	}
	if q.EstimatedTimes+q.FutureTimes > 0 {
		if err := s.qualityTimesExamples(ctx, profile, q); err != nil {
			return err
		}
	}
	if q.DuplicateReceipts > 0 {
		if err := s.qualityDuplicateGroups(ctx, profile, q); err != nil {
			return err
		}
		if err := s.qualityDuplicateExamples(ctx, profile, q); err != nil {
			return err
		}
	}
	return s.qualityGaps(ctx, profile, q)
}

// qualityDurations counts listens without a measured play time and without any duration at all.
func (s *Sqlite) qualityDurations(ctx context.Context, profile int32, q *db.IngestQuality) error {
	return s.queryRowContext(ctx, qualityDurationsSQL, profile).Scan(&q.TotalListens, &q.MissingPlayed, &q.MissingAll)
}

// qualityReceiptCounts reads the three receipt-based totals in one pass: estimated times,
// future times and decided duplicates.
func (s *Sqlite) qualityReceiptCounts(ctx context.Context, profile int32, q *db.IngestQuality) error {
	return s.queryRowContext(ctx, qualityReceiptCountsSQL,
		qualitySecondsPerDay, profile, qualityExcludedSource).Scan(&q.EstimatedTimes, &q.FutureTimes, &q.DuplicateReceipts)
}

// qualityTimesExamples lists the latest suspicious-time receipts, bounded and newest first.
func (s *Sqlite) qualityTimesExamples(ctx context.Context, profile int32, q *db.IngestQuality) error {
	rows, err := s.queryContext(ctx, qualityTimesExamplesSQL,
		profile, qualityExcludedSource, qualitySecondsPerDay, qualityExampleLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		example, err := qualityExample(rows)
		if err != nil {
			return err
		}
		q.SuspiciousExamples = append(q.SuspiciousExamples, example)
	}
	return rows.Err()
}

// qualityDuplicateGroups breaks the duplicate total down by source, largest first (bounded).
func (s *Sqlite) qualityDuplicateGroups(ctx context.Context, profile int32, q *db.IngestQuality) error {
	rows, err := s.queryContext(ctx, qualityDuplicatesGroupsSQL,
		profile, qualityExcludedSource, qualityGroupLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var group db.IngestQualityGroup
		if err := rows.Scan(&group.Source, &group.Count); err != nil {
			return err
		}
		q.DuplicateBySource = append(q.DuplicateBySource, group)
	}
	return rows.Err()
}

// qualityDuplicateExamples lists the latest duplicate receipts, bounded and newest first.
func (s *Sqlite) qualityDuplicateExamples(ctx context.Context, profile int32, q *db.IngestQuality) error {
	rows, err := s.queryContext(ctx, qualityDuplicatesExamplesSQL,
		profile, qualityExcludedSource, qualityExampleLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		example, err := qualityExample(rows)
		if err != nil {
			return err
		}
		q.DuplicateExamples = append(q.DuplicateExamples, example)
	}
	return rows.Err()
}

// qualityExample scans one bounded display row shared by the suspicious and duplicate lists.
func qualityExample(rows *sql.Rows) (db.IngestQualityExample, error) {
	var example db.IngestQualityExample
	var listenedAt sql.NullInt64
	var received int64
	if err := rows.Scan(&example.Source, &listenedAt, &received, &example.Precision); err != nil {
		return example, err
	}
	example.Received = time.Unix(received, 0).UTC()
	if listenedAt.Valid {
		example.ListenedAt = time.Unix(listenedAt.Int64, 0).UTC()
	}
	return example, nil
}

// qualityGaps counts sources quiet for a week or more and the longest stretch between
// consecutive dated listens. Neither is a fault: long breaks are usually time away from music.
func (s *Sqlite) qualityGaps(ctx context.Context, profile int32, q *db.IngestQuality) error {
	cutoff := time.Now().Add(-qualityStaleAfter).Unix()
	if err := s.queryRowContext(ctx, qualityStaleCountSQL, profile, cutoff).Scan(&q.StaleSources); err != nil {
		return err
	}
	if q.StaleSources > 0 {
		rows, err := s.queryContext(ctx, qualityStaleListSQL, profile, cutoff, qualityGroupLimit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var source db.IngestStaleSource
			var received int64
			if err := rows.Scan(&source.Integration, &source.Source, &source.Client, &received); err != nil {
				return err
			}
			source.Received = time.Unix(received, 0).UTC()
			q.StaleSourceList = append(q.StaleSourceList, source)
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	// One ordered streaming pass finds the largest gap between adjacent dated listens; short gaps
	// are dropped in the presentation, not in the scan. The covering index keeps the pass O(n)
	// with constant memory, without materializing a window.
	rows, err := s.queryContext(ctx, qualityGapScanSQL, profile, db.DatedListenStart)
	if err != nil {
		return err
	}
	defer rows.Close()
	var previous, largest int64
	var hasPrevious bool
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			return err
		}
		if hasPrevious {
			if delta := at - previous; delta > largest {
				largest = delta
			}
		}
		previous, hasPrevious = at, true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if days := largest / qualitySecondsPerDay; days >= qualityGapMinimumDays {
		q.LargestGapDays = days
	}
	return nil
}
