package sqlite

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

const correctionRelease = "22222222-2222-4222-8222-222222222222"
const correctionGroup = "55555555-5555-4555-8555-555555555555"

// TestReleaseAlternatingGroup217 fixes repeated requests when the group is omitted intermittently.
func TestReleaseAlternatingGroup217(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws/2/release/"+correctionRelease {
			calls++
			fmt.Fprintf(w, `{"id":%q,"date":"2001","genres":[{"name":"rock","count":3}],"release-group":{"id":%q}}`, correctionRelease, correctionGroup)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	base := ingest.Snapshot{Title: "Alt song", Artist: "Alt artist", Release: "Alt album"}
	for i := 0; i < 6; i++ {
		snap := base
		if i%2 == 1 {
			snap.ReleaseGroupMBID = correctionGroup
		}
		id := admitOccurrenceFixture(t, s, snap, 1700008000+int64(i*100), fmt.Sprintf("alt-%d", i))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		if i == 0 {
			execSQL(t, s, `UPDATE releases SET musicbrainz_id=? WHERE id=(SELECT o.release_id FROM occurrences o JOIN ingest_events e ON e.occurrence_id=o.id WHERE e.receipt_id=?)`, correctionRelease, id)
		}
		_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
	}
	require.LessOrEqual(t, calls, 2)
}

// TestReleaseAlternatingIdentifiers217 preserves a marker when only one of the IDs is present.
func TestReleaseAlternatingIdentifiers217(t *testing.T) {
	for _, groupFirst := range []bool{false, true} {
		for _, secondPositive := range []bool{false, true} {
			t.Run(fmt.Sprint("group-first=", groupFirst, "/second-positive=", secondPositive), func(t *testing.T) {
				s := convertedOccurrenceFixture(t)
				receipt := chainReceipt(t, s, "Alternating IDs", 1700010000)
				var occurrence int64
				require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&occurrence))
				claim := enrichmentClaim{profile: 1, occurrence: occurrence}
				var calls int
				for i := 0; i < 6; i++ {
					snap := ingest.Snapshot{}
					if (i%2 == 0) == groupFirst {
						snap.ReleaseGroupMBID = correctionGroup
					} else {
						snap.ReleaseMBID = correctionRelease
					}
					targets, err := s.metadataTargets(t.Context(), claim, snap, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
					require.NoError(t, err)
					if len(targets) > 0 {
						calls++
						err = s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
							if calls == 2 && secondPositive {
								kept, err := retainReleaseAbsence(t.Context(), tx, claim, enrichment.MusicBrainzDescriptor.Source, "fixture", targets[0])
								if err != nil {
									return err
								}
								require.True(t, kept)
								return nil
							}
							return storeEnrichmentAbsence(t.Context(), tx, claim, enrichment.MusicBrainzDescriptor.Source, "fixture", targets[0], true)
						})
						require.NoError(t, err)
					}
				}
				require.LessOrEqual(t, calls, 2)
				require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE length(mbid)=16 AND length(group_mbid)=16`))
				for _, snap := range []ingest.Snapshot{{ReleaseMBID: "66666666-6666-4666-8666-666666666666"}, {ReleaseGroupMBID: "77777777-7777-4777-8777-777777777777"}} {
					targets, err := s.metadataTargets(t.Context(), claim, snap, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
					require.NoError(t, err)
					require.Len(t, targets, 1)
				}
			})
		}
	}
}

// TestRecordingDirectPersistence217 stores the direct date and retries only transient failures.
func TestRecordingDirectPersistence217(t *testing.T) {
	for _, tc := range []struct {
		name, date                    string
		status, calls, dates, markers int
	}{
		{"date", "1999-05-01", 200, 1, 1, 0},
		{"empty", "", 200, 1, 0, 1},
		{"temporary failure", "", 500, 2, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ws/2/recording/"+fixtureRecording {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				calls++
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"id":%q,"first-release-date":%q}`, fixtureRecording, tc.date)
			}))
			defer server.Close()
			for i := 0; i < 2; i++ {
				r := enrichment.NewRegistry()
				require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
				require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
				snap := ingest.Snapshot{Title: "Direct", Artist: "Artist", Release: "Album", Recording: fixtureRecording}
				admitOccurrenceFixture(t, s, snap, 1700011000+int64(i), fmt.Sprintf("direct-%d", i))
				resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
				_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
				require.NoError(t, err)
			}
			require.Equal(t, tc.calls, calls)
			require.Equal(t, tc.dates, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE kind='first_recording_date'`))
			require.Equal(t, tc.markers, scalar(t, s, `SELECT count(*) FROM enrichment_absences WHERE occurrence_id IS NOT NULL`))
		})
	}
}
