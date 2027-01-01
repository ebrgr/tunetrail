package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// TestIdentityAbsenceLifecycle exercises durable misses, errors, evidence changes and reconsultation.
func TestIdentityAbsenceLifecycle(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	response := enrichment.Result{Status: enrichment.Absent, IdentityAbsent: true}
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(chainDescriptor("fixture", 100, enrichment.ChainIdentity), chainProvider{"fixture-instance", func(context.Context, enrichment.Request) enrichment.Result { calls++; return response }}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	s.absenceKinds = map[string][]db.EnrichmentAbsenceKind{"fixture": {db.EnrichmentAbsenceTrack}}
	snapshot := ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album"}
	admit := func(n int) string {
		id := admitOccurrenceFixture(t, s, snapshot, 1700000000+int64(n), fmt.Sprintf("id-%d", n))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		return id
	}
	run := func() { _, err := s.ResolveNextEnrichmentChain(t.Context(), registry); require.NoError(t, err) }
	first := admit(1)
	run()
	require.Equal(t, 1, calls)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, first)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM identity_absences`))
	admit(2)
	run()
	require.Equal(t, 1, calls)
	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Count)
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	response = enrichment.Result{Status: enrichment.Failed}
	run()
	require.Equal(t, 2, calls)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM identity_absences`))
	response = enrichment.Result{Status: enrichment.Absent, IdentityAbsent: true}
	admit(3)
	run()
	require.Equal(t, 3, calls)
	snapshot.DurationMS = 220000
	admit(4)
	run()
	require.Equal(t, 4, calls)
	// Catalog evidence changes invalidate the previous empty answer.
	execSQL(t, s, `INSERT INTO track_aliases(track_id,alias,source,is_primary) VALUES(?, 'Alternate fictional title', 'fixture', 0)`, occurrence)
	admit(5)
	run()
	require.Equal(t, 5, calls)
}

// TestIdentityPartialRequiresAnotherLookup preserves the remaining open artist after a recording match.
func TestIdentityPartialRequiresAnotherLookup(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(chainDescriptor("partial", 100, enrichment.ChainIdentity), chainProvider{"partial-instance", func(_ context.Context, request enrichment.Request) enrichment.Result {
		calls++
		if calls == 1 {
			return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{recordingDeclaration("partial")}}
		}
		require.Equal(t, fixtureRecording, request.Snapshot.Recording)
		return enrichment.Result{Status: enrichment.Absent, IdentityAbsent: true}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	for i := range 3 {
		admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Partial", Artist: "Partial artist", Release: "Partial album"}, 1700050000+int64(i*100), fmt.Sprintf("partial-%d", i))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
		require.NoError(t, err)
		if i == 0 {
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM identity_absences`))
		}
	}
	require.Equal(t, 2, calls)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM identity_absences`))
}

// TestIdentityConcurrentReconsultRestarts prevents a late empty answer from swallowing a reconsult.
func TestIdentityConcurrentReconsultRestarts(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	calls := 0
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(chainDescriptor("race-source", 100, enrichment.ChainIdentity), chainProvider{"race-instance", func(_ context.Context, _ enrichment.Request) enrichment.Result {
		calls++
		if calls == 1 {
			close(started)
			<-release
		}
		return enrichment.Result{Status: enrichment.Absent, IdentityAbsent: true}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	receipt := chainReceipt(t, s, "Concurrent", 1700051000)
	occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipt)
	done := make(chan error, 1)
	go func() { _, err := s.ResolveNextEnrichmentChain(t.Context(), registry); done <- err }()
	<-started
	require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
	close(release)
	require.NoError(t, <-done)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM identity_absences`))
	require.Equal(t, "pending", jobState(t, s, receipt))
	_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.Equal(t, 2, calls)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM identity_absences`))
}

// TestIdentityUsesRecordedNormalization fences misses by the text actually queried for each receipt.
func TestIdentityUsesRecordedNormalization(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var titles []string
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(chainDescriptor("normalization", 100, enrichment.ChainIdentity), chainProvider{"instance", func(_ context.Context, r enrichment.Request) enrichment.Result {
		titles = append(titles, r.Snapshot.Title)
		return enrichment.Result{Status: enrichment.Absent, IdentityAbsent: true}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snap := ingest.Snapshot{Title: "Song [Official Video]", Artist: "Band", Release: "Album"}
	run := func(stamp int64) {
		listen(t, s, snap, stamp)
		_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
		require.NoError(t, err)
	}
	run(1700060000)
	rule := activeRule(t, s, videoSuffix)
	run(1700060100)
	rule.Operation = ingest.Replace
	rule.Pattern = "Song [Official Video]"
	rule.Replacement = "Different"
	edited, err := s.SaveMetadataRule(t.Context(), rule)
	require.NoError(t, err)
	require.NoError(t, s.SetMetadataRuleActive(t.Context(), edited.ID, edited.Revision, true))
	run(1700060200)
	require.Equal(t, []string{"Song [Official Video]", "Song", "Different"}, titles)
}

// TestIdentityServicesPersistMisses exercises each real provider through simulated HTTP and fresh caches.
func TestIdentityServicesPersistMisses(t *testing.T) {
	for _, name := range []string{"navidrome-subsonic", "musicbrainz", "listenbrainz"} {
		t.Run(name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			if name == "listenbrainz" {
				approveListenBrainz175(t, s, 1, enrichment.ListenBrainzBase, "fictional-token")
			}
			calls := 0
			fail := false
			handler := func(w http.ResponseWriter, r *http.Request) {
				calls++
				if fail {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				switch name {
				case "navidrome-subsonic":
					fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{}}}`)
				case "musicbrainz":
					fmt.Fprint(w, `{"count":0,"recordings":[]}`)
				default:
					fmt.Fprint(w, `{}`)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(handler))
			defer server.Close()
			configure := func() *enrichment.Registry {
				registry := enrichment.NewRegistry()
				switch name {
				case "navidrome-subsonic":
					p, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
					require.NoError(t, err)
					require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, p))
				case "musicbrainz":
					require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: handlerClient(handler)})))
				default:
					require.NoError(t, registry.Register(enrichment.ListenBrainzDescriptor, enrichment.NewListenBrainzProvider(listenBrainz175Fixture(t, handler))))
				}
				require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
				return registry
			}
			snapshot := ingest.Snapshot{Title: "Service song", Artist: "Service artist", Release: "Service album"}
			registry := configure()
			receipt := admitOccurrenceFixture(t, s, snapshot, 1700070000, "service-1")
			resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
			_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM identity_absences`))
			registry = configure()
			admitOccurrenceFixture(t, s, snapshot, 1700070100, "service-2")
			resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
			_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			occurrence := scalar(t, s, `SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipt)
			require.NoError(t, s.ReconsultEnrichmentAbsences(t.Context(), 1, []db.EnrichmentAbsenceRef{{Kind: db.EnrichmentAbsenceTrack, ID: int64(occurrence)}}))
			fail = true
			failing := func(t *testing.T) {
				_, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
				require.NoError(t, err)
			}
			if name == "musicbrainz" {
				withFakeClock(t, failing) // It waits between the refused requests.
			} else {
				failing(t)
			}
			require.Greater(t, calls, 1)
			afterFailure := calls
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM identity_absences`))
			fail = false
			registry = configure()
			admitOccurrenceFixture(t, s, snapshot, 1700070200, "service-3")
			resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
			_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
			require.NoError(t, err)
			require.Equal(t, afterFailure+1, calls)
		})
	}
}

// TestIdentityFingerprintScopesEvidence checks that irrelevant timing and source-specific fields do not reopen a miss.
func TestIdentityFingerprintScopesEvidence(t *testing.T) {
	claim := enrichmentClaim{catalog: `{"disc":1,"track":2,"duration":100,"release_mbid":"id","credits":[]}`}
	request := enrichment.Request{Snapshot: ingest.Snapshot{Title: "Song", Artist: "Artist", Release: "Album", DurationMS: 100, DiscNumber: 1, TrackNumber: 2}}
	original, err := identityFingerprint(claim, request, enrichment.ListenBrainzDescriptor.ID)
	require.NoError(t, err)
	request.Snapshot.DurationMS = 200
	request.Snapshot.DiscNumber = 3
	claim.catalog = `{"disc":3,"track":2,"duration":200,"release_mbid":"id","credits":[]}`
	changed, err := identityFingerprint(claim, request, enrichment.ListenBrainzDescriptor.ID)
	require.NoError(t, err)
	require.Equal(t, original, changed)
	request.Snapshot.Title = "Other"
	changed, err = identityFingerprint(claim, request, enrichment.ListenBrainzDescriptor.ID)
	require.NoError(t, err)
	require.NotEqual(t, original, changed)
}

// TestCanceledIdentityNeverWrites rejects a late empty answer after the caller cancels.
func TestCanceledIdentityNeverWrites(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	entered := make(chan struct{})
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(chainDescriptor("cancel-source", 100, enrichment.ChainIdentity), chainProvider{"instance", func(ctx context.Context, _ enrichment.Request) enrichment.Result {
		close(entered)
		<-ctx.Done()
		return enrichment.Result{Status: enrichment.Absent, IdentityAbsent: true, DefinitiveAbsent: true}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	chainReceipt(t, s, "Cancel", 1700080000)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.ResolveNextEnrichmentChain(ctx, registry); done <- err }()
	<-entered
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM identity_absences`))
}

// TestIdentityAbsenceScopesProfileAndInstance keeps one source's miss from covering another scope.
func TestIdentityAbsenceScopesProfileAndInstance(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	c := enrichmentClaim{profile: 1, occurrence: 1}
	digest := make([]byte, 32)
	require.NoError(t, s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		return writeIdentityAbsence(t.Context(), tx, c, "fictional-source", "instance-one", digest, true)
	}))
	marked, err := s.identityMarked(t.Context(), c, "fictional-source", "instance-one", digest)
	require.NoError(t, err)
	require.True(t, marked)
	marked, err = s.identityMarked(t.Context(), c, "fictional-source", "instance-two", digest)
	require.NoError(t, err)
	require.False(t, marked)
	c.profile = 2
	marked, err = s.identityMarked(t.Context(), c, "fictional-source", "instance-one", digest)
	require.NoError(t, err)
	require.False(t, marked)
}
