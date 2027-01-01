package sqlite

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/ebrgr/tunetrail/internal/relayoutbox"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// boundaryHistory admits every historical occurrence through the production scanner.
func boundaryHistory(t *testing.T, s *Sqlite) *enrichment.Registry {
	t.Helper()
	registry := historyRegistry(t, s, func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Absent}
	})
	s.historyProfile, s.historyOccurrence = 0, 0
	s.historyScanAfter = time.Time{}
	for range 20 {
		found, err := s.QueueHistoricalEnrichment(t.Context())
		require.NoError(t, err)
		if !found {
			return registry
		}
	}
	t.Fatal("historical fixture did not drain")
	return nil
}

// TestHistoricalBoundaryExportPreservesProvenance compares the complete export before and after
// enrichment admission, including real duplicate receipts and receipt-free archive restores.
func TestHistoricalBoundaryExportPreservesProvenance(t *testing.T) {
	for _, kind := range []string{"legacy", "receipted", "archive"} {
		t.Run(kind, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			if kind != "legacy" {
				receipt := chainReceipt(t, s, "Original provenance", 1700010000)
				second := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Original provenance", Artist: "Original provenance artist", Release: "Original provenance album"}, 1700010000, "real-duplicate")
				resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events a JOIN ingest_events b USING(profile_id,event_id) WHERE a.receipt_id=? AND b.receipt_id=? AND b.state='duplicate'`, receipt, second))
			}
			if kind == "archive" {
				target, _, _ := migrationDB(t, currentSchemaVersion)
				for _, profile := range []int32{1, 2} {
					testfixtures.Profile(t, target, int(profile), fmt.Sprintf("archive-%d", profile), "Archive", 0)
					page, err := s.GetExportPage(t.Context(), db.GetExportPageOpts{ProfileID: profile, Limit: 100})
					require.NoError(t, err)
					count, err := target.RestoreArchive(t.Context(), profile, page)
					require.NoError(t, err)
					require.Equal(t, len(page), count)
				}
				s = target
				require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events`))
			}
			before := map[int32][]*db.ExportItem{}
			for _, profile := range []int32{1, 2} {
				page, err := s.GetExportPage(t.Context(), db.GetExportPageOpts{ProfileID: profile, Limit: 100})
				require.NoError(t, err)
				before[profile] = page
			}
			boundaryHistory(t, s)
			require.Positive(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE source_type='enrichment-history'`))
			for _, profile := range []int32{1, 2} {
				after, err := s.GetExportPage(t.Context(), db.GetExportPageOpts{ProfileID: profile, Limit: 100})
				require.NoError(t, err)
				require.Equal(t, before[profile], after, "internal receipts must not become exported provenance or change received metadata")
				for _, item := range after {
					require.NotContains(t, string(item.Provenance), "enrichment-history")
					require.NotContains(t, string(item.Provenance), "history:")
				}
			}
		})
	}
}

// boundaryReceiptState reads the durable receipt decision used in boundary assertions.
func boundaryReceiptState(t *testing.T, s *Sqlite, receipt string) string {
	t.Helper()
	var state string
	require.NoError(t, s.db.QueryRow(`SELECT state FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&state))
	return state
}

// TestHistoricalBoundaryInboxAndHealth exercises both partial-day receipt reads and the full-day
// projection, including a real receipt sharing the synthetic key/client/metadata dimensions.
func TestHistoricalBoundaryInboxAndHealth(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Inbox original", Artist: "Artist", Release: "Album"}, now.Unix(), "inbox-original")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	require.NotEmpty(t, receipt)
	duplicate := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Inbox original", Artist: "Artist", Release: "Album"}, now.Unix(), "inbox-real-duplicate")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	require.Equal(t, "duplicate", boundaryReceiptState(t, s, duplicate))
	// Its internal receipt sorts after genuine receipts in the same second, so an unfiltered
	// example query would expose this catalog-only title instead of the received one.
	execSQL(t, s, `INSERT INTO tracks(id,release_id,duration) VALUES(999,1,100);
 INSERT INTO track_aliases VALUES(999,'Internal-only example','fixture',1);
 INSERT INTO artist_tracks VALUES(1,999,1);
 INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,999,77,'archive_restore')`)
	day := now.Truncate(24 * time.Hour)
	windows := [][2]time.Time{{day, now.Add(time.Hour)}, {day.Add(-time.Hour), day.Add(25 * time.Hour)}, {day, day.Add(24 * time.Hour)}}
	before := make([][]db.IngestInboxGroup, len(windows))
	for i, window := range windows {
		var err error
		before[i], err = s.IngestInbox(t.Context(), 1, nil, window[0], window[1])
		require.NoError(t, err)
		require.Len(t, before[i], 1)
		require.EqualValues(t, 2, before[i][0].Total)
		require.EqualValues(t, 1, before[i][0].Duplicate)
		require.Equal(t, "Inbox original", before[i][0].Examples[1].Title)
	}
	health, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	provenance, err := s.ListenProvenance(t.Context(), 1, 1, 42)
	require.NoError(t, err)
	plan, err := s.PreviewProfileDelete(t.Context(), 1, "track", 1)
	require.NoError(t, err)
	discard, err := s.IngestDiscardPreview(t.Context(), 1, "", 1)
	require.NoError(t, err)
	boundaryHistory(t, s)
	for i, window := range windows {
		after, err := s.IngestInbox(t.Context(), 1, nil, window[0], window[1])
		require.NoError(t, err)
		require.Equal(t, before[i], after, "internal receipts must disappear from counts and examples in edge ranges and full UTC days")
		key := int64(0)
		selected, err := s.IngestInbox(t.Context(), 1, &key, window[0], window[1])
		require.NoError(t, err)
		require.Equal(t, before[i], selected)
		other, err := s.IngestInbox(t.Context(), 2, nil, window[0], window[1])
		require.NoError(t, err)
		require.Empty(t, other, "a profile containing only historical checkpoints must not expose even a zero-total group")
	}
	afterHealth, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.Equal(t, health, afterHealth, "sources, integrations, decisions and review counts must remain unchanged")
	afterProvenance, err := s.ListenProvenance(t.Context(), 1, 1, 42)
	require.NoError(t, err)
	require.Equal(t, provenance, afterProvenance)
	afterPlan, err := s.PreviewProfileDelete(t.Context(), 1, "track", 1)
	require.NoError(t, err)
	require.Equal(t, plan, afterPlan)
	afterDiscard, err := s.IngestDiscardPreview(t.Context(), 1, "", 1)
	require.NoError(t, err)
	require.Equal(t, discard, afterDiscard)
	// Compaction preserves the counters too, including their synthetic exclusion.
	execSQL(t, s, `UPDATE ingest_events SET original_snapshot=json_object('cleared',inbox_metadata,'client',health_client) WHERE source_type='enrichment-history'`)
	after, err := s.IngestInbox(t.Context(), 1, nil, windows[1][0], windows[1][1])
	require.NoError(t, err)
	require.Equal(t, before[1], after)
}

// historicalRelayProbe observes the real worker's dispatch boundary without allowing network I/O.
type historicalRelayProbe struct {
	*Sqlite
	polls   chan struct{}
	targets atomic.Int64
}

func (p *historicalRelayProbe) NextRelayWork(ctx context.Context) (time.Time, error) {
	next, err := p.Sqlite.NextRelayWork(ctx)
	select {
	case p.polls <- struct{}{}:
	default:
	}
	return next, err
}
func (p *historicalRelayProbe) RelayTarget(context.Context, relay.Batch) (string, string, relay.NetworkPolicy, error) {
	p.targets.Add(1)
	return "", "", relay.NetworkPolicy{}, db.ErrNotFound
}

// TestHistoricalBoundaryNeverRelays proves that approved relay generations do not turn internal
// receipts into outbox intentions, and the production workers never reach their sender boundary.
func TestHistoricalBoundaryNeverRelays(t *testing.T) {
	s, _ := relayStoreFixture(t)
	execSQL(t, s, `UPDATE relay_destinations SET url=? WHERE profile_id=1`, enrichment.ListenBrainzBase)
	registry := boundaryHistory(t, s)
	for {
		found, err := s.ResolveNextHistoricalEnrichmentChain(t.Context(), registry)
		require.NoError(t, err)
		if !found {
			break
		}
	}
	require.Positive(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE source_type='enrichment-history' AND relay_admission_generation IS NOT NULL`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM outbox`))
	require.Zero(t, scalar(t, s, `SELECT sum(open_count) FROM relay_destinations`))
	probe := &historicalRelayProbe{Sqlite: s, polls: make(chan struct{}, 4)}
	ctx, cancel := context.WithCancel(t.Context())
	done := relayoutbox.Run(ctx, ctx, probe, "fixture-agent")
	defer func() { cancel(); <-done }()
	for range 4 {
		select {
		case <-probe.polls:
		case <-time.After(time.Second):
			t.Fatal("relay workers did not poll")
		}
	}
	require.Zero(t, probe.targets.Load(), "no target lookup or delivery may start")
}

// TestHistoricalBoundaryExistingRelayPayload stays bound to the accepted API receipt even when
// the historical job links exactly the same event as an already queued delivery.
func TestHistoricalBoundaryExistingRelayPayload(t *testing.T) {
	s, _ := relayStoreFixture(t)
	execSQL(t, s, `UPDATE relay_destinations SET url=? WHERE profile_id=1`, enrichment.ListenBrainzBase)
	relayReceipt(t, s, 1, "original-for-relay", time.Now().Add(-time.Minute))
	resolveOccurrenceFixture(t, s, nil)
	// Leave this queued event as the only listen of its occurrence in the profile.
	execSQL(t, s, `DELETE FROM listens WHERE profile_id=1 AND track_id=(SELECT occurrence_id FROM ingest_events WHERE receipt_id='original-for-relay') AND event_id<>(SELECT event_id FROM ingest_events WHERE receipt_id='original-for-relay')`)
	batch, err := s.ClaimRelayBatch(t.Context(), time.Now())
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	before, err := s.RelayPayload(t.Context(), batch, batch.Items[0])
	require.NoError(t, err)
	boundaryHistory(t, s)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events h JOIN ingest_events original USING(profile_id,event_id) WHERE h.source_type='enrichment-history' AND original.receipt_id='original-for-relay' AND h.relay_admission_generation=original.relay_admission_generation`), "the synthetic receipt must share the exact queued event and approved generation")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM outbox`))
	after, err := s.RelayPayload(t.Context(), batch, batch.Items[0])
	require.NoError(t, err)
	require.Equal(t, before, after)
}

// TestHistoricalBoundaryReviewCannotTargetInternalReceipts proves list, bulk and direct actions
// remain limited to actual ingestion work, with unchanged real pending-review confirmations.
func TestHistoricalBoundaryReviewCannotTargetInternalReceipts(t *testing.T) {
	s, _ := relayStoreFixture(t)
	require.NoError(t, s.SetIngestReview(t.Context(), 1, true))
	relayReceipt(t, s, 1, "real-review", time.Unix(42, 0))
	resolveOccurrenceFixture(t, s, nil)
	before, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.Equal(t, 1, before.ReviewCount)
	discard, err := s.IngestDiscardPreview(t.Context(), 1, "", 1)
	require.NoError(t, err)
	boundaryHistory(t, s)
	after, err := s.IngestHealth(t.Context(), 1)
	require.NoError(t, err)
	require.Equal(t, before.Reviews, after.Reviews)
	require.Equal(t, before.ReviewCount, after.ReviewCount)
	require.Equal(t, before.ReviewSame, after.ReviewSame)
	require.Equal(t, before.ReviewDifferent, after.ReviewDifferent)
	afterDiscard, err := s.IngestDiscardPreview(t.Context(), 1, "", 1)
	require.NoError(t, err)
	require.Equal(t, discard, afterDiscard)
	// Direct attempts cannot promote a synthetic duplicate into a review or another listen.
	err = s.ResolveIngestReview(t.Context(), 1, 1, db.IngestReviewDecision{Receipt: "history:1:1", Version: 1, Value: "different"})
	require.ErrorIs(t, err, db.ErrConflict)
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM listens`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE receipt_id='history:1:1' AND state='duplicate'`))
	require.Len(t, before.Reviews[0].Candidates, 1)
	require.NoError(t, s.ResolveIngestReview(t.Context(), 1, 1, db.IngestReviewDecision{Receipt: "real-review", Version: before.Reviews[0].Version, Value: "same", Candidate: before.Reviews[0].Candidates[0].Event}))
	require.Equal(t, "duplicate", boundaryReceiptState(t, s, "real-review"))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM listens`))

}

// assertHistoricalBoundaryClean checks references and owned integrations, beyond FK validity.
func assertHistoricalBoundaryClean(t *testing.T, s *Sqlite) {
	t.Helper()
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM integrations i WHERE i.source_type='enrichment-history' AND NOT EXISTS(SELECT 1 FROM ingest_events e WHERE e.profile_id=i.profile_id AND e.source_instance_id=i.id)`), "unused internal integrations must be removed")
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_jobs j LEFT JOIN ingest_events e USING(receipt_id) WHERE e.receipt_id IS NULL`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_provider_runs r LEFT JOIN enrichment_jobs j USING(receipt_id) WHERE j.receipt_id IS NULL`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events e LEFT JOIN listens l USING(profile_id,event_id) WHERE e.source_type='enrichment-history' AND l.event_id IS NULL`))
	require.Equal(t, scalar(t, s, `SELECT count(*) FROM ingest_events`), scalar(t, s, `SELECT coalesce(sum(total),0) FROM ingest_inbox_daily`), "frozen projection triggers remain consistent across cascades")
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_source_summary x LEFT JOIN ingest_events e ON e.profile_id=x.profile_id AND e.receipt_id=x.receipt_id WHERE e.receipt_id IS NULL`), "source summaries must not retain deleted receipts")
	assertForeignKeys(t, s)
}

// TestHistoricalBoundaryDeletion covers tuple and event deletion, personal history, catalog delete
// operations, whole-database purge and profile removal, preserving other profiles when scoped.
func TestHistoricalBoundaryDeletion(t *testing.T) {
	for _, kind := range []string{"listen-tuple", "listen-event", "profile-history", "global-history", "catalog-track", "catalog-album", "catalog-artist", "profile-account"} {
		t.Run(kind, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			personal, err := s.PreviewProfileDelete(t.Context(), 1, "track", 1)
			require.NoError(t, err)
			require.EqualValues(t, 2, personal.Count)
			boundaryHistory(t, s)
			execSQL(t, s, `INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,finished_at) SELECT receipt_id,'history-fixture','identity','failed',1 FROM enrichment_jobs`)
			var first, last string
			require.NoError(t, s.db.QueryRow(`SELECT event_id FROM listens WHERE profile_id=1 AND track_id=1`).Scan(&first))
			require.NoError(t, s.db.QueryRow(`SELECT event_id FROM listens WHERE profile_id=1 AND track_id=70`).Scan(&last))
			switch kind {
			case "listen-tuple", "listen-event":
				if kind == "listen-tuple" {
					err = s.DeleteListen(db.WithProfile(t.Context(), 1), 1, time.Unix(42, 0))
				} else {
					err = s.DeleteListenEvent(db.WithProfile(t.Context(), 1), first)
				}
				require.NoError(t, err)
				assertHistoricalBoundaryClean(t, s)
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM integrations WHERE id='history:1'`), "the second historical receipt still owns the integration")
				require.NoError(t, s.DeleteListenEvent(db.WithProfile(t.Context(), 1), last))
			case "profile-history":
				after, err := s.PreviewProfileDelete(t.Context(), 1, "track", 1)
				require.NoError(t, err)
				require.Equal(t, personal, after)
				count, err := s.ApplyProfileDelete(t.Context(), personal)
				require.NoError(t, err)
				require.EqualValues(t, 2, count)
			case "global-history":
				require.NoError(t, s.PurgeAllData(t.Context()))
			case "catalog-track":
				require.NoError(t, s.DeleteTrack(t.Context(), 1))
			case "catalog-album":
				require.NoError(t, s.DeleteAlbum(t.Context(), 1))
			case "catalog-artist":
				require.NoError(t, s.DeleteArtist(t.Context(), 1))
			case "profile-account":
				require.NoError(t, s.DeleteListeningProfile(t.Context(), 2, "Two", 1))
			}
			assertHistoricalBoundaryClean(t, s)
			if kind == "listen-tuple" || kind == "listen-event" || kind == "profile-history" {
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=2`))
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE profile_id=2 AND source_type='enrichment-history'`))
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM integrations WHERE id='source'`), "non-owned integrations survive")
			}
		})
	}
}

// TestHistoricalBoundaryDeleteDuringLookup fences late answers after the synthetic receipt and
// its integration were removed by a real listen or history deletion.
func TestHistoricalBoundaryDeleteDuringLookup(t *testing.T) {
	for _, history := range []bool{false, true} {
		t.Run(fmt.Sprintf("history=%t", history), func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			started, release := make(chan struct{}), make(chan struct{})
			registry := historyRegistry(t, s, func(ctx context.Context, _ enrichment.Request) enrichment.Result {
				close(started)
				select {
				case <-ctx.Done():
					return enrichment.Result{Status: enrichment.Failed}
				case <-release:
				}
				return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{{Entity: "recording", Field: "genre", Value: "late answer", Source: "history-fixture", ObservedAt: time.Now()}}}
			})
			_, err := s.QueueHistoricalEnrichment(t.Context())
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { _, err := s.ResolveNextHistoricalEnrichmentChain(ctx, registry); done <- err; close(done) }()
			defer func() { cancel(); <-done }() //nolint:errcheck // only waits for the goroutine to end
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("historical source did not start")
			}
			if history {
				plan, err := s.PreviewProfileDelete(t.Context(), 1, "track", 1)
				require.NoError(t, err)
				_, err = s.ApplyProfileDelete(t.Context(), plan)
				require.NoError(t, err)
			} else {
				var event string
				require.NoError(t, s.db.QueryRow(`SELECT event_id FROM ingest_events WHERE receipt_id='history:1:1'`).Scan(&event))
				require.NoError(t, s.DeleteListenEvent(db.WithProfile(t.Context(), 1), event))
			}
			assertHistoricalBoundaryClean(t, s)
			close(release)
			require.NoError(t, <-done)
			assertHistoricalBoundaryClean(t, s)
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE value='late answer'`))
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM listens WHERE profile_id=2`))
		})
	}
}
