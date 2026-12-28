package sqlite

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestHistoricalScanUsesOccurrenceIndex guards ISSUE-401: without planner statistics SQLite chose
// the per-profile event index and walked every ingest event of the profile for each listen.
func TestHistoricalScanUsesOccurrenceIndex(t *testing.T) {
	s := mergeFixture(t)
	for name, check := range map[string]struct {
		query string
		args  []any
	}{
		"scan":    {historyScan, []any{0, 0}},
		"recheck": {historyCovered, []any{1, 1}},
		"album":   {historyAlbumScan, []any{1, 1, 0}},
	} {
		rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+check.query, check.args...)
		require.NoError(t, err, name)
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			plan = append(plan, detail)
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
		joined := strings.Join(plan, "\n")
		require.Contains(t, joined, "SEARCH e USING INDEX idx_ingest_occurrence (occurrence_id=?)", name)
		require.NotContains(t, joined, "idx_ingest_profile_time", name)
	}
}
