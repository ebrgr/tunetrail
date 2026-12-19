package sqlite

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// TestIdentityLateAnswerIsDiscarded exercises the attempt deadline without canceling the parent.
func TestIdentityLateAnswerIsDiscarded(t *testing.T) {
	for _, outcome := range []string{"absence", "identifier"} {
		t.Run(outcome, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			calls := 0
			registry := enrichment.NewRegistry()
			require.NoError(t, registry.Register(chainDescriptor("late-source", 100, enrichment.ChainIdentity), chainProvider{"late-instance", func(ctx context.Context, _ enrichment.Request) enrichment.Result {
				calls++
				if calls > 1 {
					return enrichment.Result{Status: enrichment.Failed}
				}
				<-ctx.Done()
				if outcome == "absence" {
					return enrichment.Result{Status: enrichment.Absent, IdentityAbsent: true}
				}
				return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{recordingDeclaration("late-source")}}
			}}))
			require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
			snap := ingest.Snapshot{Title: "Deadline song", Artist: "Deadline artist", Release: "Deadline album"}
			admitOccurrenceFixture(t, s, snap, 1700100000, "deadline-one")
			resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
			synctest.Test(t, func(t *testing.T) {
				// The virtual clock advances to the actual 60-second attempt deadline immediately.
				_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
				require.NoError(t, err)
			})
			require.Equal(t, 1, calls)
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM identity_absences`))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE source='late-source'`))
			admitOccurrenceFixture(t, s, snap, 1700100100, "deadline-two")
			resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
			_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
			require.NoError(t, err)
			require.Equal(t, 2, calls, "the next listen must consult the source again")
		})
	}
}

// TestIdentityEvidenceChangesDuringLookup rejects both declarations and empty answers after concurrent evidence changes.
func TestIdentityEvidenceChangesDuringLookup(t *testing.T) {
	for _, evidence := range []string{"isrc", "identifier"} {
		for _, outcome := range []string{"absence", "identifier"} {
			t.Run(evidence+"/"+outcome, func(t *testing.T) {
				s := convertedOccurrenceFixture(t)
				entered, release := make(chan struct{}), make(chan struct{})
				registry := enrichment.NewRegistry()
				require.NoError(t, registry.Register(chainDescriptor("fenced-source", 100, enrichment.ChainIdentity), chainProvider{"fenced-instance", func(context.Context, enrichment.Request) enrichment.Result {
					close(entered)
					<-release
					if outcome == "absence" {
						return enrichment.Result{Status: enrichment.Absent, IdentityAbsent: true}
					}
					return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{recordingDeclaration("fenced-source")}}
				}}))
				require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
				receipt := chainReceipt(t, s, fmt.Sprintf("Fence %s %s", evidence, outcome), 1700110000)
				done := make(chan error, 1)
				go func() { _, err := s.ResolveNextEnrichmentChain(t.Context(), registry); done <- err }()
				<-entered
				if evidence == "identifier" {
					execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,source,instance,value,observed_at)
    SELECT profile_id,recording_id,occurrence_id,event_id,'mbid','other-source','other-instance',?,'2026-01-01T00:00:00Z' FROM ingest_events WHERE receipt_id=?`, knownArtist174, receipt)
				} else {
					execSQL(t, s, `INSERT INTO metadata_sources(source,instance) VALUES('other-source','other-instance')`)
					execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at)
    SELECT e.profile_id,e.occurrence_id,src.id,'isrc','USABC1234567','2026-01-01T00:00:00Z' FROM ingest_events e CROSS JOIN metadata_sources src WHERE e.receipt_id=? AND src.source='other-source'`, receipt)
				}
				close(release)
				require.NoError(t, <-done)
				require.Zero(t, scalar(t, s, `SELECT count(*) FROM identity_absences`))
				require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE source='fenced-source'`))
			})
		}
	}
}
