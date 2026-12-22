package sqlite

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/stretchr/testify/require"
)

// claimBefore403 is the single statement that the split search replaced; %s is the class operator.
const claimBefore403 = `SELECT receipt_id FROM enrichment_jobs WHERE ((state='found' AND lease='metadata-retry' AND lease_until<=?2 AND attempts<6) OR state='pending' OR (state='working' AND lease_until<=?1) OR (?2>0 AND state IN ('failed','found') AND attempts<6 AND (lease_until IS NULL OR lease_until<=?2) AND EXISTS(SELECT 1 FROM enrichment_provider_runs r WHERE r.receipt_id=enrichment_jobs.receipt_id AND r.state='failed' AND r.finished_at<=?2-` + enrichmentRetryDelay + `))) AND EXISTS (SELECT 1 FROM ingest_events e WHERE e.receipt_id=enrichment_jobs.receipt_id AND e.source_type%s'enrichment-history') ORDER BY state IN ('failed','found'), rowid LIMIT 1`

// TestClaimCandidateMatchesFormerStatement403 compares the split search with the statement it
// replaced over random queues, for both worker classes and with retries paused or not.
func TestClaimCandidateMatchesFormerStatement403(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result { return enrichment.Result{} })
	var receipts []string
	for i := range 24 {
		receipts = append(receipts, chainReceipt(t, s, fmt.Sprintf("Track %d", i), 1700000000+int64(i)))
	}
	var provider string
	require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT id FROM enrichment_providers LIMIT 1`).Scan(&provider))
	random := rand.New(rand.NewSource(403))
	now := time.Now().Unix()
	pick := func(query string, retryAt int64) string {
		var receipt string
		rows, err := s.db.QueryContext(t.Context(), query, now, retryAt)
		require.NoError(t, err)
		defer rows.Close()
		if rows.Next() {
			require.NoError(t, rows.Scan(&receipt))
		}
		require.NoError(t, rows.Err())
		return receipt
	}
	chosen := 0
	for round := range 300 {
		execSQL(t, s, `DELETE FROM enrichment_provider_runs`)
		for _, receipt := range receipts {
			state := []string{"pending", "working", "found", "failed", "absent", "ambiguous", "disabled"}[random.Intn(7)]
			var lease, until any
			// Pending rows with a lease are not written today, but the schema allows them.
			if state == "working" || random.Intn(3) == 0 {
				lease, until = []string{"metadata-retry", "owner", "owner:recovery"}[random.Intn(3)], now+int64(random.Intn(400)-200)
			}
			execSQL(t, s, `UPDATE enrichment_jobs SET state=?,lease=?,lease_until=?,attempts=? WHERE receipt_id=?`, state, lease, until, random.Intn(8), receipt)
			source := "listenbrainz"
			if random.Intn(3) == 0 {
				source = "enrichment-history"
			}
			execSQL(t, s, `UPDATE ingest_events SET source_type=? WHERE receipt_id=?`, source, receipt)
			for _, chain := range []string{"identity", "metadata"} {
				if random.Intn(3) == 0 {
					age := []int64{-10, 30, 59, 60, 61, 299, 301, 1801, 7201, 43201}[random.Intn(10)]
					execSQL(t, s, `INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,finished_at) VALUES(?,?,?,?,?)`,
						receipt, provider, chain, []string{"failed", "failed", "ambiguous"}[random.Intn(3)], now-age)
				}
			}
		}
		for _, retryAt := range []int64{now, 0} {
			live := pick(fmt.Sprintf(claimBefore403, "<>"), retryAt)
			history := pick(fmt.Sprintf(claimBefore403, "="), retryAt)
			require.Equal(t, live, pick(claimCandidateLive, retryAt), "live, round %d, retryAt %d", round, retryAt)
			require.Equal(t, history, pick(claimCandidateHistory, retryAt), "history, round %d, retryAt %d", round, retryAt)
			if live != "" || history != "" {
				chosen++
			}
		}
	}
	require.Greater(t, chosen, 300, "the random queues must exercise the search")

	// An older pending row that kept a lease still goes before a newer one without it.
	execSQL(t, s, `DELETE FROM enrichment_provider_runs; UPDATE enrichment_jobs SET state='absent',lease=NULL,lease_until=NULL; UPDATE ingest_events SET source_type='listenbrainz'`)
	execSQL(t, s, `UPDATE enrichment_jobs SET state='pending',lease='owner',lease_until=? WHERE receipt_id=?`, now+100, receipts[3])
	execSQL(t, s, `UPDATE enrichment_jobs SET state='pending' WHERE receipt_id=?`, receipts[9])
	require.Equal(t, receipts[3], pick(fmt.Sprintf(claimBefore403, "<>"), now))
	require.Equal(t, receipts[3], pick(claimCandidateLive, now))
}

// TestClaimCandidatePlan403 keeps the search from reading every finished job: failed lookups start
// from the provider runs and pending work stops at the first row in index order.
func TestClaimCandidatePlan403(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	for _, query := range []string{claimCandidateLive, claimCandidateHistory} {
		rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, 1, 1)
		require.NoError(t, err)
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
		require.Contains(t, joined, "SCAN r", joined)
		require.Contains(t, joined, "SEARCH j USING INDEX sqlite_autoindex_enrichment_jobs_1 (receipt_id=?)", joined)
		require.NotContains(t, joined, "SCAN j", joined)
		// Retries are searched once: a flattened subquery would evaluate both groups twice.
		require.Equal(t, 1, strings.Count(joined, "SCAN r"), joined)
		// The pending search is the first one and must not sort its rows.
		first := strings.Index(joined, "idx_enrichment_pending (state=? AND lease_until=?)")
		require.GreaterOrEqual(t, first, 0, joined)
		next := strings.Index(joined[first:], "SEARCH j USING INDEX idx_enrichment_pending (state=? AND lease_until>?)")
		require.GreaterOrEqual(t, next, 0, joined)
		require.NotContains(t, joined[first:first+next], "TEMP B-TREE", joined)
	}
}
