package sqlite

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/stretchr/testify/require"
)

// TestListenBrainzRowsKeepTheirOwnInstance covers the reviewer's second item: the comparison key
// applies to MusicBrainz storage only. New ListenBrainz rows must keep recording the same instance
// as before (the ListenBrainz base URL), never a hash.
func TestListenBrainzRowsKeepTheirOwnInstance(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	require.NoError(t, s.ConfigureEnrichment(t.Context(), false))
	approveListenBrainz175(t, s, 1, enrichment.ListenBrainzBase, "profile-one")
	snapshot := ingest.Snapshot{Title: "Instance song", Artist: "A & B", ArtistNames: []string{"A", "B"}, Release: "Instance album"}
	id := admitOccurrenceFixture(t, s, snapshot, 1700000750, "instance-fallback")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	requireReceiptState(t, s, id, "accepted")

	client := listenBrainz175Fixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"recording_mbid":%q,"recording_name":"Instance song","artist_credit_name":"A & B","release_name":"Instance album",
			"artist_mbids":[%q,%q],"metadata":{"artist":{"artists":[{"name":"B","artist_mbid":%q},{"name":"A","artist_mbid":%q}]}}}`,
			fixtureRecording, knownArtist174, enrichedArtist174, enrichedArtist174, knownArtist174)
	})
	found, err := s.ResolveNextEnrichmentWithFallback(t.Context(), nil, client)
	require.NoError(t, err)
	require.True(t, found)

	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE source=?`, enrichment.ListenBrainzSource))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE source=? AND instance=?`,
		enrichment.ListenBrainzSource, enrichment.ListenBrainzBase),
		"ListenBrainz rows keep the instance the service always recorded")
	require.Equal(t, enrichment.ListenBrainzBase, scalarStr(t, s, `SELECT coalesce(instance,'') FROM enrichment_jobs WHERE receipt_id=?`, id),
		"the job row keeps the ListenBrainz instance as before")
}

// TestMusicBrainzRepairStripsCredentialsAndMergesRows covers the reviewer's first item (option A):
// at configuration the legacy MusicBrainz instances recorded with the raw URL (including one with
// a credential) are rewritten to the credential-free key, rows that coincide are united onto one
// source, and only exact duplicates are deleted. Navidrome and ListenBrainz rows stay untouched,
// the run is idempotent and independent of the current configuration.
func TestMusicBrainzRepairStripsCredentialsAndMergesRows(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	credential := "usuario:senha-ficticia"
	rawCred := "https://" + credential + "@mirror.example.com/mbz"
	rawClean := "https://mirror.example.com/mbz"
	key := enrichment.InstanceKey(rawClean)
	subsonicInstance := "subsonic-hash"
	recording := "11111111-1111-4111-8111-111111111111"
	releaseMBID := "22222222-2222-4222-8222-222222222222"
	groupMBID := "44444444-4444-4444-8444-444444444444"
	artistMBID := "33333333-3333-4333-8333-333333333333"
	otherRecording := "99999999-9999-4999-8999-999999999999"
	subsonicValue := "88888888-8888-4888-8888-888888888888"

	receiptA := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Repair A", Artist: "Repair artist", Release: "Repair album"}, 1700009000, "repair-a")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	receiptB := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Repair B", Artist: "Repair artist B", Release: "Repair album B"}, 1700009100, "repair-b")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})

	var occA, recA, artistA, releaseA, occB, recB, artistB int64
	var eventA, eventB string
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,recording_id FROM ingest_events WHERE receipt_id=?`, receiptA).Scan(&occA, &recA))
	require.NoError(t, s.db.QueryRow(`SELECT event_id FROM ingest_events WHERE receipt_id=?`, receiptA).Scan(&eventA))
	require.NoError(t, s.db.QueryRow(`SELECT artist_id FROM artist_aliases WHERE alias='Repair artist'`).Scan(&artistA))
	require.NoError(t, s.db.QueryRow(`SELECT release_id FROM occurrences WHERE id=?`, occA).Scan(&releaseA))
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,recording_id FROM ingest_events WHERE receipt_id=?`, receiptB).Scan(&occB, &recB))
	require.NoError(t, s.db.QueryRow(`SELECT event_id FROM ingest_events WHERE receipt_id=?`, receiptB).Scan(&eventB))
	require.NoError(t, s.db.QueryRow(`SELECT artist_id FROM artist_aliases WHERE alias='Repair artist B'`).Scan(&artistB))

	// Seed exactly what earlier versions recorded for the same mirror in two spellings, plus rows
	// of the other services that the repair must never touch.
	execSQL(t, s, `INSERT INTO metadata_sources(source,instance) VALUES(?,?),(?,?),(?,?),(?,?)`,
		enrichment.MusicBrainzDescriptor.Source, rawCred, enrichment.MusicBrainzDescriptor.Source, rawClean,
		enrichment.SubsonicDescriptor.Source, subsonicInstance, enrichment.ListenBrainzSource, enrichment.ListenBrainzBase)
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) SELECT 1,?,id,'genre','Rock','2026-01-01' FROM metadata_sources WHERE source=? AND instance=?`, occA, enrichment.MusicBrainzDescriptor.Source, rawCred)
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) SELECT 1,?,id,'genre','Rock','2026-01-01' FROM metadata_sources WHERE source=? AND instance=?`, occA, enrichment.MusicBrainzDescriptor.Source, rawClean)
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) SELECT 1,?,id,'tag','Live','2026-01-01' FROM metadata_sources WHERE source=? AND instance=?`, artistA, enrichment.MusicBrainzDescriptor.Source, rawClean)
	execSQL(t, s, `INSERT INTO metadata_retries(profile_id,occurrence_id,source_id) SELECT 1,?,id FROM metadata_sources WHERE source=? AND instance=?`, occA, enrichment.MusicBrainzDescriptor.Source, rawCred)
	execSQL(t, s, `INSERT INTO metadata_retries(profile_id,occurrence_id,source_id) SELECT 1,?,id FROM metadata_sources WHERE source=? AND instance=?`, occA, enrichment.MusicBrainzDescriptor.Source, rawClean)
	execSQL(t, s, `INSERT INTO metadata_retries(profile_id,occurrence_id,source_id) SELECT 1,?,id FROM metadata_sources WHERE source=? AND instance=?`, occB, enrichment.MusicBrainzDescriptor.Source, rawClean)
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,mbid,partial) SELECT 1,id,?,?,0 FROM metadata_sources WHERE source=? AND instance=?`, occA, uuidBytes(recording), enrichment.MusicBrainzDescriptor.Source, rawCred)
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,group_mbid,partial) SELECT 1,id,?,?,1 FROM metadata_sources WHERE source=? AND instance=?`, occA, uuidBytes(groupMBID), enrichment.MusicBrainzDescriptor.Source, rawClean)
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,release_id,mbid,partial) SELECT 1,id,?,?,0 FROM metadata_sources WHERE source=? AND instance=?`, releaseA, uuidBytes(releaseMBID), enrichment.MusicBrainzDescriptor.Source, rawClean)
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at) SELECT 1,?,?,?,'mbid',?,?,?,?`, recA, occA, eventA, rawCred, recording, enrichment.MusicBrainzDescriptor.Source, "2026-01-01T10:00:00Z")
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at) SELECT 1,?,?,?,'mbid',?,?,?,?`, recA, occA, eventA, rawClean, recording, enrichment.MusicBrainzDescriptor.Source, "2026-01-01T09:00:00Z")
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,artist_id,event_id,kind,instance,value,source,observed_at) SELECT 1,?,?,'mbid',?,?,?,?`, artistA, eventA, rawClean, artistMBID, enrichment.MusicBrainzDescriptor.Source, "2026-01-01T09:00:00Z")
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at) SELECT 1,?,?,?,'mbid',?,?,?,?`, recB, occB, eventB, enrichment.ListenBrainzBase, otherRecording, enrichment.ListenBrainzSource, "2026-01-01T09:00:00Z")
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at) SELECT 1,?,?,?,'mbid',?,?,?,?`, recB, occB, eventB, subsonicInstance, subsonicValue, enrichment.SubsonicDescriptor.Source, "2026-01-01T09:00:00Z")
	execSQL(t, s, `INSERT INTO enrichment_jobs(receipt_id,state,instance) VALUES(?,'failed',?),(?,'found',?)`, receiptA, rawClean, receiptB, enrichment.ListenBrainzBase)
	execSQL(t, s, `INSERT OR IGNORE INTO enrichment_providers(id,enabled,available,priority,identity,metadata,eligibility) VALUES('musicbrainz',1,1,150,1,1,'configured'),('listenbrainz',1,1,200,1,0,'profile-relay')`)
	execSQL(t, s, `INSERT INTO enrichment_provider_runs(receipt_id,provider,chain,state,instance,finished_at) VALUES(?,'musicbrainz','identity','failed',?,1),(?,'listenbrainz','identity','found',?,1)`, receiptA, rawCred, receiptB, enrichment.ListenBrainzBase)

	// Prove the starting state: foreign keys connected and per-profile digests of the content that
	// must survive (values, retry marks, descriptive observations without the duplicated spelling).
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM pragma_foreign_key_check`))
	descriptiveDigest := `SELECT group_concat(v,';') FROM (SELECT DISTINCT profile_id||'|'||coalesce(artist_id,0)||'|'||coalesce(occurrence_id,0)||'|'||coalesce(release_id,0)||'|'||kind||'|'||value AS v FROM descriptive_metadata WHERE profile_id=1 ORDER BY v)`
	retriesDigest := `SELECT group_concat(v,';') FROM (SELECT DISTINCT profile_id||'|'||occurrence_id AS v FROM metadata_retries WHERE profile_id=1 ORDER BY v)`
	valuesDigest := `SELECT group_concat(v,';') FROM (SELECT DISTINCT profile_id||'|'||coalesce(artist_id,0)||'|'||coalesce(recording_id,0)||'|'||coalesce(release_id,0)||'|'||coalesce(occurrence_id,0)||'|'||event_id||'|'||kind||'|'||value||'|'||source AS v FROM metadata_values WHERE profile_id=1 ORDER BY v)`
	beforeDescriptive := scalarStr(t, s, descriptiveDigest)
	beforeRetries := scalarStr(t, s, retriesDigest)
	beforeValues := scalarStr(t, s, valuesDigest)
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM metadata_sources`))
	require.Equal(t, 5, scalar(t, s, `SELECT count(*) FROM metadata_values`))

	// The repair runs at configuration even with an invalid (nil) MusicBrainz provider.
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, nil))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))

	// Every MusicBrainz instance column now carries the key; the other services keep their values.
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_sources WHERE source=?`, enrichment.MusicBrainzDescriptor.Source))
	require.Equal(t, key, scalarStr(t, s, `SELECT instance FROM metadata_sources WHERE source=?`, enrichment.MusicBrainzDescriptor.Source))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_sources WHERE source=? AND instance=?`, enrichment.SubsonicDescriptor.Source, subsonicInstance))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_sources WHERE source=? AND instance=?`, enrichment.ListenBrainzSource, enrichment.ListenBrainzBase))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE source=? AND instance_key(instance)<>instance`, enrichment.MusicBrainzDescriptor.Source))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE source=? AND instance=?`, enrichment.ListenBrainzSource, enrichment.ListenBrainzBase))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE source=? AND instance=?`, enrichment.SubsonicDescriptor.Source, subsonicInstance))
	require.Equal(t, key, scalarStr(t, s, `SELECT coalesce(instance,'') FROM enrichment_provider_runs WHERE provider='musicbrainz'`))
	require.Equal(t, enrichment.ListenBrainzBase, scalarStr(t, s, `SELECT coalesce(instance,'') FROM enrichment_provider_runs WHERE provider='listenbrainz'`))
	require.Equal(t, key, scalarStr(t, s, `SELECT coalesce(instance,'') FROM enrichment_jobs WHERE receipt_id=?`, receiptA))
	require.Equal(t, enrichment.ListenBrainzBase, scalarStr(t, s, `SELECT coalesce(instance,'') FROM enrichment_jobs WHERE receipt_id=?`, receiptB))

	// Values, retry marks and descriptive observations survive; only exact duplicates are gone.
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM descriptive_metadata`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM metadata_retries`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM metadata_values`))
	require.Equal(t, beforeDescriptive, scalarStr(t, s, descriptiveDigest))
	require.Equal(t, beforeRetries, scalarStr(t, s, retriesDigest))
	require.Equal(t, beforeValues, scalarStr(t, s, valuesDigest))

	// The merged no-data mark keeps both rows' information: definitive partial, both MBIDs.
	var mergedPartial int
	var mergedMBID, mergedGroup []byte
	require.NoError(t, s.db.QueryRow(`SELECT a.partial,a.mbid,a.group_mbid FROM enrichment_absences a JOIN metadata_sources src ON src.id=a.source_id WHERE a.occurrence_id=? AND src.instance=?`, occA, key).Scan(&mergedPartial, &mergedMBID, &mergedGroup))
	require.Equal(t, 0, mergedPartial)
	require.Equal(t, uuidBytes(recording), mergedMBID)
	require.Equal(t, uuidBytes(groupMBID), mergedGroup)
	// The duplicate recording claim kept the earliest observation.
	require.Equal(t, "2026-01-01T09:00:00Z", scalarStr(t, s, `SELECT observed_at FROM metadata_values WHERE source=? AND value=? AND recording_id IS NOT NULL`, enrichment.MusicBrainzDescriptor.Source, recording))
	// The release mark was repointed, not lost.
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_absences a JOIN metadata_sources src ON src.id=a.source_id WHERE a.release_id=? AND src.instance=? AND a.partial=0`, releaseA, key))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM pragma_foreign_key_check`))

	// The credential is gone from every column of every enrichment table.
	assertNoCredentialInTables(t, s, credential, "metadata_sources", "metadata_values", "enrichment_jobs", "enrichment_provider_runs", "descriptive_metadata", "metadata_retries", "enrichment_absences")

	// A second configuration changes nothing.
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	require.Equal(t, 3, scalar(t, s, `SELECT count(*) FROM metadata_sources`))
	require.Equal(t, 4, scalar(t, s, `SELECT count(*) FROM metadata_values`))
	require.Equal(t, key, scalarStr(t, s, `SELECT coalesce(instance,'') FROM enrichment_jobs WHERE receipt_id=?`, receiptA))
	assertNoCredentialInTables(t, s, credential, "metadata_sources", "metadata_values", "enrichment_jobs", "enrichment_provider_runs", "descriptive_metadata", "metadata_retries", "enrichment_absences")
}

// assertNoCredentialInTables scans every column of the given tables for the fictional credential.
func assertNoCredentialInTables(t *testing.T, s *Sqlite, credential string, tables ...string) {
	t.Helper()
	pattern := "%" + credential + "%"
	for _, table := range tables {
		rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
		require.NoError(t, err)
		var columns []string
		for rows.Next() {
			var cid int
			var name, columnType string
			var notNull, pk int
			var dflt any
			require.NoError(t, rows.Scan(&cid, &name, &columnType, &notNull, &dflt, &pk))
			columns = append(columns, name)
		}
		require.NoError(t, rows.Err())
		rows.Close()
		for _, column := range columns {
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM `+table+` WHERE CAST(`+column+` AS TEXT) LIKE ?`, pattern), table+"."+column)
		}
	}
}
