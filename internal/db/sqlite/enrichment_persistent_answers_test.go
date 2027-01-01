package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// TestMusicBrainzEmptyAnswersSurviveRestart records separate entity misses and invalidates changed IDs.
func TestMusicBrainzEmptyAnswersSurviveRestart(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	newRegistry := func() *enrichment.Registry {
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		return r
	}
	r := newRegistry()
	snapshot := ingest.Snapshot{Title: "Marks song", Artist: "Marks artist", Release: "Marks album"}
	first := admitOccurrenceFixture(t, s, snapshot, 1700007000, "marks-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	execSQL(t, s, `UPDATE recordings SET musicbrainz_id=? WHERE id=(SELECT recording_id FROM ingest_events WHERE receipt_id=?)`, fixtureRecording, first)
	execSQL(t, s, `UPDATE releases SET musicbrainz_id=? WHERE id=(SELECT o.release_id FROM occurrences o JOIN ingest_events e ON e.occurrence_id=o.id WHERE e.receipt_id=?)`, "22222222-2222-4222-8222-222222222222", first)
	execSQL(t, s, `UPDATE artists SET musicbrainz_id=? WHERE id=(SELECT artist_id FROM artist_aliases WHERE alias='Marks artist')`, "33333333-3333-4333-8333-333333333333")
	worked, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, worked)
	require.Equal(t, 3, calls)
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	r = newRegistry()
	_ = admitOccurrenceFixture(t, s, snapshot, 1700007100, "marks-2")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	worked, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, worked)
	require.Equal(t, 3, calls)
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	execSQL(t, s, `UPDATE artists SET musicbrainz_id=? WHERE musicbrainz_id=?`, "44444444-4444-4444-8444-444444444444", "33333333-3333-4333-8333-333333333333")
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM artists WHERE musicbrainz_id='44444444-4444-4444-8444-444444444444'`))
	_ = admitOccurrenceFixture(t, s, snapshot, 1700007200, "marks-3")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	worked, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, worked)
	require.Equal(t, 4, calls)
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	other := enrichment.NewRegistry()
	require.NoError(t, other.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL+"/other", "test", chainMusicBrainzBudget{client: server.Client()})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), other))
	admitOccurrenceFixture(t, s, snapshot, 1700007250, "marks-other")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), other)
	require.NoError(t, err)
	require.Equal(t, 7, calls)
	require.Equal(t, 6, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
}

// TestMusicBrainzStoredLimitsPreserveManual checks limits across separate write passes.
func TestMusicBrainzStoredLimitsPreserveManual(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	id := chainReceipt(t, s, "Limit", 1700007700)
	var occurrence, artist int64
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, id).Scan(&occurrence))
	require.NoError(t, s.db.QueryRow(`SELECT artist_id FROM artist_aliases WHERE alias='Limit artist'`).Scan(&artist))
	c := enrichmentClaim{profile: 1, occurrence: occurrence, artists: map[string]int64{"Limit artist": artist}}
	write := func(source, entity, name, kind, value string) {
		t.Helper()
		err := s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
			return writeDescriptiveDeclaration(t.Context(), tx, c, "fixture", enrichment.Declaration{Source: source, Entity: entity, Name: name, Field: kind, Value: value, ObservedAt: time.Now()})
		})
		require.NoError(t, err)
	}
	write("manual", "recording", "", "genre", "User choice")
	for _, value := range []string{"Rock", "Jazz", "Folk"} {
		write(enrichment.MusicBrainzDescriptor.Source, "recording", "", "genre", value)
		write(enrichment.MusicBrainzDescriptor.Source, "release", "", "genre", value)
		write(enrichment.MusicBrainzDescriptor.Source, "artist", "Limit artist", "tag", value)
	}
	write(enrichment.MusicBrainzDescriptor.Source, "recording", "", "tag", "No track tags")
	err := s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		return writeDescriptiveDeclaration(t.Context(), tx, c, "another-instance", enrichment.Declaration{Source: enrichment.MusicBrainzDescriptor.Source, Entity: "recording", Field: "genre", Value: "Other genre", ObservedAt: time.Now()})
	})
	require.NoError(t, err)
	target := enrichment.MetadataTarget{Entity: "recording", MBID: fixtureRecording}
	err = s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		empty, err := metadataAnswerHasNoStoredValues(t.Context(), tx, c, enrichment.MusicBrainzDescriptor.Source, "another-instance", target)
		if err != nil {
			return err
		}
		require.True(t, empty)
		return storeEnrichmentAbsence(t.Context(), tx, c, enrichment.MusicBrainzDescriptor.Source, "another-instance", target, true)
	})
	require.NoError(t, err)
	targets, err := s.metadataTargets(t.Context(), c, ingest.Snapshot{Recording: fixtureRecording}, nil, enrichment.MusicBrainzDescriptor.Source, "another-instance")
	require.NoError(t, err)
	require.Empty(t, targets)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id WHERE s.source='manual' AND m.value='User choice'`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id WHERE s.source=? AND m.occurrence_id IS NOT NULL AND m.kind='genre'`, enrichment.MusicBrainzDescriptor.Source))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id WHERE s.source=? AND m.occurrence_id IS NOT NULL AND m.kind='tag'`, enrichment.MusicBrainzDescriptor.Source))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id WHERE s.source=? AND m.release_id IS NOT NULL AND m.kind='genre'`, enrichment.MusicBrainzDescriptor.Source))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM descriptive_metadata m JOIN metadata_sources s ON s.id=m.source_id WHERE s.source=? AND m.artist_id IS NOT NULL AND m.kind='tag'`, enrichment.MusicBrainzDescriptor.Source))
}

// TestReleaseGroupCorrectionInvalidatesMissingGroupAfterEditionData keeps MBID changes visible.
func TestReleaseGroupCorrectionInvalidatesMissingGroupAfterEditionData(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	id := chainReceipt(t, s, "Group correction", 1700007750)
	var occurrence int64
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, id).Scan(&occurrence))
	c := enrichmentClaim{profile: 1, occurrence: occurrence}
	old := enrichment.MetadataTarget{Entity: "release", MBID: "22222222-2222-4222-8222-222222222222", GroupMBID: "33333333-3333-4333-8333-333333333333"}
	err := s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		if err := writeDescriptiveDeclaration(t.Context(), tx, c, "fixture", enrichment.Declaration{Source: enrichment.MusicBrainzDescriptor.Source, Entity: "release", Field: "release_date", Value: "2000", ObservedAt: time.Now()}); err != nil {
			return err
		}
		return storeEnrichmentAbsence(t.Context(), tx, c, enrichment.MusicBrainzDescriptor.Source, "fixture", old, true)
	})
	require.NoError(t, err)
	snap := ingest.Snapshot{ReleaseMBID: old.MBID, ReleaseGroupMBID: old.GroupMBID}
	targets, err := s.metadataTargets(t.Context(), c, snap, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
	require.NoError(t, err)
	require.Empty(t, targets)
	snap.ReleaseGroupMBID = "44444444-4444-4444-8444-444444444444"
	targets, err = s.metadataTargets(t.Context(), c, snap, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
	require.NoError(t, err)
	require.Len(t, targets, 1)
	require.Equal(t, snap.ReleaseGroupMBID, targets[0].GroupMBID)
	err = s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		return clearEnrichmentAbsence(t.Context(), tx, c, enrichment.MusicBrainzDescriptor.Source, "fixture", targets[0])
	})
	require.NoError(t, err)
	targets, err = s.metadataTargets(t.Context(), c, snap, nil, enrichment.MusicBrainzDescriptor.Source, "fixture")
	require.NoError(t, err)
	require.Empty(t, targets)
}

// TestMusicBrainzMetadataIsReusedAfterRestart verifies durable entity values.
func TestMusicBrainzMetadataIsReusedAfterRestart(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		paths = append(paths, r.URL.Path)
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": id, "first-release-date": "2001", "genres": []any{map[string]any{"name": "Rock", "count": 5}}, "tags": []any{map[string]any{"name": "Live", "count": 3}}, "date": "2002-01", "release-group": map[string]any{"first-release-date": "2001"}, "country": "GB"}))
	}))
	defer server.Close()
	newRegistry := func() *enrichment.Registry {
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		return r
	}
	r := newRegistry()
	snap := ingest.Snapshot{Title: "Values song", Artist: "Values artist", Release: "Values album"}
	id := admitOccurrenceFixture(t, s, snap, 1700007500, "values-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	execSQL(t, s, `UPDATE recordings SET musicbrainz_id=? WHERE id=(SELECT recording_id FROM ingest_events WHERE receipt_id=?)`, fixtureRecording, id)
	execSQL(t, s, `UPDATE releases SET musicbrainz_id=? WHERE id=(SELECT o.release_id FROM occurrences o JOIN ingest_events e ON e.occurrence_id=o.id WHERE e.receipt_id=?)`, "22222222-2222-4222-8222-222222222222", id)
	execSQL(t, s, `UPDATE artists SET musicbrainz_id=? WHERE id=(SELECT artist_id FROM artist_aliases WHERE alias='Values artist')`, "33333333-3333-4333-8333-333333333333")
	_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, 3, calls)
	count := scalar(t, s, `SELECT count(*) FROM descriptive_metadata`)
	require.Equal(t, 9, count)
	r = newRegistry()
	admitOccurrenceFixture(t, s, snap, 1700007600, "values-2")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, 3, calls)
	require.Equal(t, count, scalar(t, s, `SELECT count(*) FROM descriptive_metadata`))
	third := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Another song", Artist: "Values artist", Release: "Values album"}, 1700007650, "values-3")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	execSQL(t, s, `UPDATE recordings SET musicbrainz_id=? WHERE id=(SELECT recording_id FROM ingest_events WHERE receipt_id=?)`, "55555555-5555-4555-8555-555555555555", third)
	_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	// #85: a new provider first asks for the known album with its tracks; this recording is not on
	// it, so it is then asked on its own.
	require.Equal(t, 5, calls)
	require.Equal(t, "/ws/2/release/22222222-2222-4222-8222-222222222222", paths[3])
	require.Equal(t, "/ws/2/recording/55555555-5555-4555-8555-555555555555", paths[4])
	otherRegistry := func() *enrichment.Registry {
		other := enrichment.NewRegistry()
		require.NoError(t, other.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL+"/other", "test", chainMusicBrainzBudget{client: server.Client()})))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), other))
		return other
	}
	beforeOther := scalar(t, s, `SELECT count(*) FROM descriptive_metadata`)
	for i := range 2 {
		other := otherRegistry()
		admitOccurrenceFixture(t, s, snap, 1700007660+int64(i), fmt.Sprintf("values-other-%d", i))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err = s.ResolveNextEnrichmentChain(t.Context(), other)
		require.NoError(t, err)
	}
	require.Equal(t, 8, calls)
	require.Equal(t, beforeOther, scalar(t, s, `SELECT count(*) FROM descriptive_metadata`))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM enrichment_absences a JOIN metadata_sources src ON src.id=a.source_id WHERE instance_key(src.instance)=?`, enrichment.InstanceKey(server.URL+"/other")))
}

// TestMusicBrainzMetadataUsesPriorSourceID obtains the recording ID during the same job.
func TestMusicBrainzMetadataUsesPriorSourceID(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"id":%q,"first-release-date":"2000","genres":[{"name":"Rock","count":2}]}`, id)
	}))
	defer server.Close()
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(enrichment.SubsonicDescriptor, chainProvider{"nav-instance", func(_ context.Context, req enrichment.Request) enrichment.Result {
		if req.Chain == enrichment.ChainIdentity {
			return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{recordingDeclaration("navidrome-subsonic")}}
		}
		return enrichment.Result{Status: enrichment.Absent}
	}}))
	require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	snap := ingest.Snapshot{Title: "Prior ID", Artist: "Artist", Release: "Album", ArtistMBIDs: []string{"33333333-3333-4333-8333-333333333333"}}
	admitOccurrenceFixture(t, s, snap, 1700007701, "prior-id")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.GreaterOrEqual(t, calls, 2)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE kind='first_recording_date' AND value='2000'`))
}

// TestMusicBrainzMetadataFencesChangedDeclarations discards a result if its identity evidence changes.
func TestMusicBrainzMetadataFencesChangedDeclarations(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var receipt string
	var changed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !changed.Swap(true) {
			execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at)
 SELECT profile_id,recording_id,occurrence_id,event_id,'mbid','other',?,'other','2026-01-01' FROM ingest_events WHERE receipt_id=?`, "99999999-9999-4999-8999-999999999999", receipt)
		}
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"id":%q,"first-release-date":"2000","genres":[{"name":"Rock","count":2}]}`, id)
	}))
	defer server.Close()
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	snap := ingest.Snapshot{Title: "Fence", Artist: "Artist", Release: "Album", ArtistMBIDs: []string{"33333333-3333-4333-8333-333333333333"}}
	receipt = admitOccurrenceFixture(t, s, snap, 1700007702, "fence-id")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	execSQL(t, s, `UPDATE recordings SET musicbrainz_id=? WHERE id=(SELECT recording_id FROM ingest_events WHERE receipt_id=?)`, fixtureRecording, receipt)
	_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, changed.Load())
	require.Equal(t, "failed", jobState(t, s, receipt))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM descriptive_metadata`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
}

// TestSubsonicEmptyAnswerSurvivesRestartAndIsInstanceScoped avoids repeated searches.
func TestSubsonicEmptyAnswerSurvivesRestartAndIsInstanceScoped(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[]}}}`)
	}))
	defer server.Close()
	registry := func(params string) *enrichment.Registry {
		p, err := enrichment.NewSubsonic(server.URL, params, "test", time.Second, time.Nanosecond)
		require.NoError(t, err)
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.SubsonicDescriptor, p))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		return r
	}
	snap := ingest.Snapshot{Title: "Absent", Artist: "Artist", Release: "Album"}
	for i, params := range []string{"", "", "library=other"} {
		r := registry(params)
		admitOccurrenceFixture(t, s, snap, 1700007400+int64(i), fmt.Sprintf("sub-absent-%d", i))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
	}
	require.Equal(t, 2, calls)
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
}

// TestSubsonicFailureRemainsRetryable never stores a negative answer on HTTP failure.
func TestSubsonicFailureRemainsRetryable(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	for i := range 2 {
		p, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
		require.NoError(t, err)
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.SubsonicDescriptor, p))
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Offline", Artist: "Artist", Release: "Album"}, 1700007800+int64(i), fmt.Sprintf("offline-%d", i))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
	}
	require.GreaterOrEqual(t, calls, 2)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
}

// TestNewSourceAfterSubsonicAbsence keeps the other source eligible on the next listen.
func TestNewSourceAfterSubsonicAbsence(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	navCalls, otherCalls := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		navCalls++
		fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[]}}}`)
	}))
	defer server.Close()
	p, err := enrichment.NewSubsonic(server.URL, "", "test", time.Second, time.Nanosecond)
	require.NoError(t, err)
	newRegistry := func(includeOther bool) *enrichment.Registry {
		r := enrichment.NewRegistry()
		require.NoError(t, r.Register(enrichment.SubsonicDescriptor, p))
		if includeOther {
			require.NoError(t, r.Register(chainDescriptor("new-source", 250, enrichment.ChainMetadata), chainProvider{"other-instance", func(_ context.Context, _ enrichment.Request) enrichment.Result {
				otherCalls++
				return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{{Entity: "recording", Field: "genre", Value: "Jazz", Source: "new-source", ObservedAt: time.Now()}}}
			}}))
		}
		require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
		return r
	}
	snap := ingest.Snapshot{Title: "Other source", Artist: "Artist", Release: "Album"}
	for i := range 2 {
		r := newRegistry(i == 1)
		admitOccurrenceFixture(t, s, snap, 1700007900+int64(i), fmt.Sprintf("new-source-%d", i))
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
	}
	require.Equal(t, 1, navCalls)
	require.Equal(t, 1, otherCalls)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM descriptive_metadata WHERE kind='genre' AND value='Jazz'`))
}

// TestMusicBrainzTemporaryFailureDoesNotMark ensures the next listen can retry.
func TestMusicBrainzTemporaryFailureDoesNotMark(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	withFakeClock(t, func(t *testing.T) { musicBrainzTemporaryFailure(t, s) })
}

func musicBrainzTemporaryFailure(t *testing.T, s *Sqlite) {
	calls := 0
	client := handlerClient(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(http.StatusServiceUnavailable) })
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, "http://musicbrainz.test", "test", chainMusicBrainzBudget{client: client})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	id := chainReceipt(t, s, "Failure", 1700007300)
	execSQL(t, s, `UPDATE recordings SET musicbrainz_id=? WHERE id=(SELECT recording_id FROM ingest_events WHERE receipt_id=?)`, fixtureRecording, id)
	_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	require.Equal(t, "failed", jobState(t, s, id), fmt.Sprint(id))
	firstCalls := calls
	require.Greater(t, firstCalls, 0)
	r = enrichment.NewRegistry()
	require.NoError(t, r.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, "http://musicbrainz.test", "test", chainMusicBrainzBudget{client: client})))
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Failure", Artist: "Failure artist", Release: "Failure album"}, 1700007301, "failure-again")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Greater(t, calls, firstCalls)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
}
