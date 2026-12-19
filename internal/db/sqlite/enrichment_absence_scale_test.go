package sqlite

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestAbsenceListingQueryPlans builds a large fictitious library and measures the production
// listing queries. Run with TUNETRAIL_TEST_ABSENCE_SCALE=1 go test ./internal/db/sqlite
// -run 'TestAbsenceListing' -count=1 -v.
func TestAbsenceListingQueryPlans(t *testing.T) {
	if os.Getenv("TUNETRAIL_TEST_ABSENCE_SCALE") != "1" {
		t.Skip("set TUNETRAIL_TEST_ABSENCE_SCALE=1 to build the large fictitious library")
	}
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "health-one", "One", 0)
	testfixtures.Profile(t, s, 2, "health-two", "Two", 0)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, chainProvider{"subsonic-instance",
		func(context.Context, enrichment.Request) enrichment.Result {
			return enrichment.Result{Status: enrichment.Absent}
		}}))
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, chainProvider{"mb-instance",
		func(context.Context, enrichment.Request) enrichment.Result {
			return enrichment.Result{Status: enrichment.Absent}
		}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))

	execSQL(t, s, `
		WITH RECURSIVE rel(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM rel WHERE n<4000)
		INSERT INTO releases(id) SELECT n FROM rel;
		INSERT INTO release_aliases(release_id,alias,source,is_primary) SELECT id,'Album '||id,'fixture',1 FROM releases;
		WITH RECURSIVE artist(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM artist WHERE n<2000)
		INSERT INTO artists(id) SELECT n FROM artist;
		INSERT INTO artist_aliases(artist_id,alias,source,is_primary) SELECT id,'Artist '||id,'fixture',1 FROM artists;
		WITH RECURSIVE catalog(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM catalog WHERE n<20000)
		INSERT INTO tracks(id,release_id,duration) SELECT n,(n%4000)+1,180 FROM catalog;
		INSERT INTO track_aliases(track_id,alias,source,is_primary) SELECT id,'Track '||id,'fixture',1 FROM tracks;
		INSERT INTO artist_tracks(artist_id,track_id,is_primary) SELECT (id%2000)+1,id,1 FROM tracks;
		WITH RECURSIVE sample(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM sample WHERE n<300000)
		INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin)
		SELECT CASE WHEN n%6=0 THEN 2 ELSE 1 END,(n%20000)+1,1700000000+n*8,printf('event:%07d',n),'listenbrainz_api' FROM sample;
		INSERT INTO metadata_sources(source,instance) VALUES('navidrome-subsonic','subsonic-instance'),('musicbrainz-search','mb-instance');
		INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,partial)
		SELECT 1,ms.id,o.id,0 FROM occurrences o CROSS JOIN metadata_sources ms;
		INSERT INTO enrichment_absences(profile_id,source_id,release_id,partial)
		SELECT 1,ms.id,r.id,0 FROM releases r CROSS JOIN metadata_sources ms WHERE ms.source='musicbrainz-search';
		INSERT INTO enrichment_absences(profile_id,source_id,artist_id,partial)
		SELECT 1,ms.id,a.id,0 FROM artists a CROSS JOIN metadata_sources ms WHERE ms.source='musicbrainz-search';
		-- 1000 occurrences carry a value from another source and must leave the listing.
		INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at)
		SELECT 1,o.id,ms.id,'genre','Rock','2026-01-01T00:00:00Z' FROM occurrences o JOIN metadata_sources ms ON ms.source='musicbrainz-search'
		WHERE o.id<=1000;
		ANALYZE`)

	explain := func(name, query string, args ...any) {
		t.Helper()
		rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			t.Logf("%s plan: %s", name, detail)
		}
		require.NoError(t, rows.Err())
	}
	measure := func(name string, f func() error) {
		t.Helper()
		var samples []time.Duration
		for range 6 {
			started := time.Now()
			require.NoError(t, f())
			samples = append(samples, time.Since(started))
		}
		samples = samples[1:]
		slices.Sort(samples)
		t.Logf("%s: warm median %s (range %s–%s)", name, samples[2], samples[0], samples[4])
	}
	attending, err := s.attendingSources(t.Context())
	require.NoError(t, err)
	labels := absenceLabels(attending)
	t.Logf("schema v%d; occurrences %d, releases %d, artists %d, listens %d, marks %d",
		currentSchemaVersion,
		scalar(t, s, `SELECT count(*) FROM occurrences`),
		scalar(t, s, `SELECT count(*) FROM releases`),
		scalar(t, s, `SELECT count(*) FROM artists`),
		scalar(t, s, `SELECT count(*) FROM listens`),
		scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	for _, kind := range absenceKindOrder {
		explain("absence page "+string(kind), absenceKindRowsSQL(kind), 1, labels[kind], absencePageSize, 0)
		explain("absence count "+string(kind), absenceKindCountSQL(kind), 1, labels[kind])
	}
	explain("absence marks for page", `SELECT a.occurrence_id,s.source,s.instance FROM enrichment_absences a
		JOIN metadata_sources s ON s.id=a.source_id
		WHERE a.profile_id=? AND a.occurrence_id IN (SELECT value FROM json_each(?)) AND a.partial=0`, 1, `[1,2,3]`)
	measure("absence page 1", func() error {
		_, err := s.EnrichmentAbsences(t.Context(), 1, 1)
		return err
	})
	measure("absence page 800", func() error {
		_, err := s.EnrichmentAbsences(t.Context(), 1, 800)
		return err
	})
	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	// Cross-level coverage moves 1000 tracks, their 1000 releases and 1000 artists into partial.
	require.EqualValues(t, 23000, page.Count)
	require.EqualValues(t, 3000, page.PartialCount)
	require.Len(t, page.Items, absencePageSize)
	require.True(t, page.More)
}

// TestAbsenceListingPlanManyProfiles shows that with marks spread across many profiles the
// MATERIALIZED branch starts from the profile-first partial index, so a page never scans another
// profile's marks.
func TestAbsenceListingPlanManyProfiles(t *testing.T) {
	if os.Getenv("TUNETRAIL_TEST_ABSENCE_SCALE") != "1" {
		t.Skip("set TUNETRAIL_TEST_ABSENCE_SCALE=1 to build the multi-profile fixture")
	}
	s, _, _ := migrationDB(t, currentSchemaVersion)
	for i := 1; i <= 30; i++ {
		testfixtures.Profile(t, s, i, fmt.Sprintf("profile-%d", i), "P", 0)
	}
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, chainProvider{"subsonic-instance",
		func(context.Context, enrichment.Request) enrichment.Result {
			return enrichment.Result{Status: enrichment.Absent}
		}}))
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, chainProvider{"mb-instance",
		func(context.Context, enrichment.Request) enrichment.Result {
			return enrichment.Result{Status: enrichment.Absent}
		}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	execSQL(t, s, `
		INSERT INTO releases(id) VALUES(1);
		WITH RECURSIVE catalog(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM catalog WHERE n<5000)
		INSERT INTO tracks(id,release_id,duration) SELECT n,1,180 FROM catalog;
		INSERT INTO track_aliases(track_id,alias,source,is_primary) SELECT id,'Track '||id,'fixture',1 FROM tracks;
		WITH RECURSIVE sample(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM sample WHERE n<50000)
		INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin)
		SELECT (n%30)+1,(n%5000)+1,1700000000+n,'event:'||n,'listenbrainz_api' FROM sample;
		INSERT INTO metadata_sources(source,instance) VALUES('navidrome-subsonic','subsonic-instance');
		INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,partial)
		SELECT ((o.id-1)%30)+1,ms.id,o.id,0 FROM occurrences o CROSS JOIN metadata_sources ms;
		ANALYZE`)
	explain := func(name, query string, args ...any) {
		t.Helper()
		rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			t.Logf("%s plan: %s", name, detail)
		}
		require.NoError(t, rows.Err())
	}
	attending, err := s.attendingSources(t.Context())
	require.NoError(t, err)
	labels := absenceLabels(attending)
	explain("many profiles page track", absenceKindRowsSQL(db.EnrichmentAbsenceTrack), 1, labels[db.EnrichmentAbsenceTrack], absencePageSize, 0)
	explain("many profiles count track", absenceKindCountSQL(db.EnrichmentAbsenceTrack), 1, labels[db.EnrichmentAbsenceTrack])
	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	require.Len(t, page.Items, absencePageSize)
}
