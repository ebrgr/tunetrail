package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sync"

	"github.com/ebrgr/TuneTrail/internal/db"
)

// ISSUE-395: the chart aggregate is the slowest read of the home and metadata pages, so its rows
// are reused while dataVersion stands still.

// metadataChartsEntries bounds the cache: requests can name any year, month or week.
const metadataChartsEntries = 32

// metadataChartsKey identifies the listens inside an interval by the first and last of them, not
// by the requested bounds: a rolling window moves every second while holding the same listens.
type metadataChartsKey struct {
	profile     int32
	first, last int64
}

type metadataChartsEntry struct {
	version int64
	rows    []db.MetadataChartRow
}

type metadataChartsCache struct {
	mu      sync.Mutex
	entries map[metadataChartsKey]metadataChartsEntry
	order   []metadataChartsKey
}

// MetadataCharts returns the chart rows of the interval, computing them once per data version.
// Callers receive their own slice and must not change the albums it points to.
func (s *Sqlite) MetadataCharts(ctx context.Context, tf db.Timeframe) ([]db.MetadataChartRow, error) {
	profile := db.ProfileID(ctx)
	if profile <= 0 || s.changes == nil {
		return s.readMetadataCharts(ctx, tf)
	}
	version, err := s.dataVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("metadata charts: version: %w", err)
	}
	from, to := db.StatisticsTimeRange(tf)
	var first, last sql.NullInt64
	// Two subqueries let each bound come from one index seek.
	if err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT MIN(listened_at) FROM listens WHERE profile_id=?1 AND listened_at BETWEEN ?2 AND ?3),
		(SELECT MAX(listened_at) FROM listens WHERE profile_id=?1 AND listened_at BETWEEN ?2 AND ?3)`,
		profile, from.Unix(), to.Unix()).Scan(&first, &last); err != nil {
		return nil, fmt.Errorf("metadata charts: bounds: %w", err)
	}
	if !first.Valid {
		return s.readMetadataCharts(ctx, tf)
	}
	key := metadataChartsKey{profile, first.Int64, last.Int64}
	cache := &s.chartsCache
	cache.mu.Lock()
	entry, ok := cache.entries[key]
	cache.mu.Unlock()
	if ok && entry.version == version {
		return slices.Clone(entry.rows), nil
	}
	rows, err := s.readMetadataCharts(ctx, tf)
	if err != nil {
		return nil, err
	}
	after, err := s.dataVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("metadata charts: version after read: %w", err)
	}
	if after != version {
		return rows, nil
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.entries == nil {
		cache.entries = map[metadataChartsKey]metadataChartsEntry{}
	}
	if _, known := cache.entries[key]; !known {
		cache.order = append(cache.order, key)
		if len(cache.order) > metadataChartsEntries {
			delete(cache.entries, cache.order[0])
			cache.order = cache.order[1:]
		}
	}
	cache.entries[key] = metadataChartsEntry{version: version, rows: slices.Clone(rows)}
	return rows, nil
}
