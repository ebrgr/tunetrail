package sqlite

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// TestHistoricalIngestion300k measures admission plus local resolution with and without the
// historical worker over 300,000 fictional listens; no real provider or user database is used.
func TestHistoricalIngestion300k(t *testing.T) {
	if os.Getenv("TUNETRAIL_TEST_HISTORY_SCALE") != "1" {
		t.Skip("set TUNETRAIL_TEST_HISTORY_SCALE=1 for the 300k ingestion measurement")
	}
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `DELETE FROM listens;
 WITH RECURSIVE catalog(n) AS (VALUES(101) UNION ALL SELECT n+1 FROM catalog WHERE n<10100)
 INSERT INTO tracks(id,release_id,duration) SELECT n,1,180 FROM catalog;
 INSERT INTO track_aliases(track_id,alias,source,is_primary) SELECT id,'History track '||id,'fixture',1 FROM tracks WHERE id BETWEEN 101 AND 10100;
 INSERT INTO artist_tracks(artist_id,track_id,is_primary) SELECT 1,id,1 FROM tracks WHERE id BETWEEN 101 AND 10100;
 WITH RECURSIVE sample(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM sample WHERE n<300000)
 INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin)
 SELECT 1,101+(n%10000),1700000000+n*8,printf('history-scale:%07d',n),'archive_restore' FROM sample;
 ANALYZE`)
	require.Equal(t, 300000, scalar(t, s, `SELECT count(*) FROM listens`))
	r := historyRegistry(t, s, func(ctx context.Context, _ enrichment.Request) enrichment.Result {
		timer := time.NewTimer(5 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return enrichment.Result{Status: enrichment.Failed}
		case <-timer.C:
			return enrichment.Result{Status: enrichment.Absent}
		}
	})
	var sequence int64
	measure := func() []time.Duration {
		samples := make([]time.Duration, 0, 100)
		for range 100 {
			sequence++
			started := time.Now()
			receipts, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: 1, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ClientKey: fmt.Sprintf("scale-%d", sequence), ReceivedAt: time.Now(), Items: []ingest.Item{{ListenedAt: time.Unix(1900000000+sequence, 0), Snapshot: ingest.Snapshot{Title: "Live track", Artist: "Live artist", Release: "Live album"}}}})
			require.NoError(t, err)
			require.Len(t, receipts, 1)
			found, err := s.ResolveNextIngest(t.Context(), &mbz.MbzErrorCaller{})
			require.NoError(t, err)
			require.True(t, found)
			samples = append(samples, time.Since(started))
			time.Sleep(25 * time.Millisecond) // Stable offered traffic; excluded from each latency sample.
		}
		slices.Sort(samples)
		return samples
	}
	baseline := measure()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			_, err := s.QueueHistoricalEnrichment(ctx)
			if err != nil {
				done <- err
				return
			}
			_, err = s.ResolveNextHistoricalEnrichmentChain(ctx, r)
			if err != nil && ctx.Err() == nil {
				done <- err
				return
			}
			select {
			case <-ctx.Done():
				done <- nil
				return
			case <-ticker.C:
			}
		}
	}()
	active := measure()
	cancel()
	require.NoError(t, <-done)
	jobs := scalar(t, s, `SELECT count(*) FROM enrichment_jobs j JOIN ingest_events e USING(receipt_id) WHERE e.source_type='enrichment-history'`)
	require.Positive(t, jobs)
	t.Logf("300,000 listens; 10,000 historical occurrences; %d historical jobs; 100 new listens per phase; admission + local resolution; baseline p50=%s p95=%s; active p50=%s p95=%s; p95 delta=%s", jobs, baseline[50], baseline[95], active[50], active[95], active[95]-baseline[95])
	require.Less(t, active[95], baseline[95]+5*time.Millisecond, "batch must not add perceptible ingestion latency")
}
