package sqlite

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestInstanceKeySQLMatchesGo pins the SQL function to the Go key used by the provider.
func TestInstanceKeySQLMatchesGo(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	for _, value := range []string{
		"https://musicbrainz.org",
		"https://usuario:senha-ficticia@mirror.example.com/mbz?x=1#f",
		"https://mirror.example.com/mbz/",
		"test-instance",
		"a1b2c3",
	} {
		var got string
		require.NoError(t, s.db.QueryRow(`SELECT instance_key(?)`, value).Scan(&got))
		require.Equal(t, enrichment.InstanceKey(value), got, value)
	}
	var null string
	require.NoError(t, s.db.QueryRow(`SELECT coalesce(instance_key(NULL),'')`).Scan(&null))
	require.Equal(t, "", null)
}

// TestMusicBrainzCredentialNeverReachesTheDatabase covers criterion 2: a rejected endpoint writes
// nothing, and a working mirror stores only the hash of its credential-free endpoint.
func TestMusicBrainzCredentialNeverReachesTheDatabase(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	credential := "senha-ficticia"
	credURL := "https://usuario:" + credential + "@mirror.example.com/mbz"

	// The engine rejects the endpoint and registers the source as unavailable.
	_, err := enrichment.NewMusicBrainz(credURL, "test", chainMusicBrainzBudget{client: http.DefaultClient})
	require.Error(t, err)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, nil))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))

	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Cred song", Artist: "Cred artist", Release: "Cred album"}, 1700008200, "cred-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	for _, table := range []string{"metadata_sources", "metadata_values", "enrichment_provider_runs", "enrichment_jobs"} {
		require.Zero(t, scalar(t, s, `SELECT count(*) FROM `+table+` WHERE coalesce(instance,'') LIKE '%`+credential+`%'`), table)
		require.Zero(t, scalar(t, s, `SELECT count(*) FROM `+table+` WHERE coalesce(instance,'') LIKE '%mirror.example.com%'`), table)
	}

	// A working mirror stores only the credential-free hash in every instance column.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) }))
	defer server.Close()
	cleanRegistry := enrichment.NewRegistry()
	provider := newMusicBrainzProvider(t, server.URL, "test", chainMusicBrainzBudget{client: server.Client()})
	require.NotContains(t, provider.Instance(), "://", "the provider instance never carries the URL")
	require.NotContains(t, provider.Instance(), server.URL)
	require.NoError(t, cleanRegistry.Register(enrichment.MusicBrainzDescriptor, provider))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), cleanRegistry))
	second := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Clean song", Artist: "Clean artist", Release: "Clean album"}, 1700008300, "clean-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err = s.ResolveNextEnrichmentChain(t.Context(), cleanRegistry)
	require.NoError(t, err)
	key := enrichment.InstanceKey(server.URL)
	require.Equal(t, key, scalarStr(t, s, `SELECT coalesce(instance,'') FROM enrichment_jobs WHERE receipt_id=?`, second))
	require.Equal(t, key, scalarStr(t, s, `SELECT coalesce(max(instance),'') FROM enrichment_provider_runs WHERE receipt_id=?`, second))
	for _, table := range []string{"metadata_sources", "metadata_values", "enrichment_provider_runs", "enrichment_jobs"} {
		require.Zero(t, scalar(t, s, `SELECT count(*) FROM `+table+` WHERE coalesce(instance,'') LIKE '%://%'`), table)
		require.Zero(t, scalar(t, s, `SELECT count(*) FROM `+table+` WHERE coalesce(instance,'') LIKE '%`+credential+`%'`), table)
	}
}

// TestMusicBrainzLegacyRawRowsAreRecognized covers criterion 3: rows recorded by earlier versions
// under the raw URL (including one with a credential) still answer both chains, so nothing is
// re-queried and no value or no-data mark is lost. The rows themselves stay untouched (ISSUE-226).
func TestMusicBrainzLegacyRawRowsAreRecognized(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.NotFound(w, nil)
	}))
	defer server.Close()

	credential := "usuario:senha-ficticia"
	host := strings.TrimPrefix(server.URL, "http://")
	legacyRaw := "http://" + credential + "@" + host + "/mbz"
	clean := server.URL + "/mbz"
	recording := "11111111-1111-4111-8111-111111111111"
	artistID := "33333333-3333-4333-8333-333333333333"
	releaseID := "22222222-2222-4222-8222-222222222222"

	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, clean, "test", chainMusicBrainzBudget{client: server.Client()})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))

	snap := ingest.Snapshot{Title: "Legacy song", Artist: "Legacy artist", Release: "Legacy album"}
	first := admitOccurrenceFixture(t, s, snap, 1700008000, "legacy-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	var occurrence, recordingRow, artist, release int64
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,recording_id FROM ingest_events WHERE receipt_id=?`, first).Scan(&occurrence, &recordingRow))
	require.NoError(t, s.db.QueryRow(`SELECT artist_id FROM artist_aliases WHERE alias=?`, snap.Artist).Scan(&artist))
	require.NoError(t, s.db.QueryRow(`SELECT release_id FROM occurrences WHERE id=?`, occurrence).Scan(&release))
	execSQL(t, s, `UPDATE releases SET musicbrainz_id=? WHERE id=?`, releaseID, release)

	// Seed exactly what the earlier version stored for the same mirror, with the credential URL.
	execSQL(t, s, `INSERT INTO metadata_sources(source,instance) VALUES(?,?)`, enrichment.MusicBrainzDescriptor.Source, legacyRaw)
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) SELECT 1,?,id,'genre','Rock','2026-01-01' FROM metadata_sources WHERE instance=?`, occurrence, legacyRaw)
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) SELECT 1,?,id,'tag','Live','2026-01-01' FROM metadata_sources WHERE instance=?`, artist, legacyRaw)
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at) SELECT 1,?,?,(SELECT event_id FROM ingest_events WHERE receipt_id=?),'mbid',?,?,'musicbrainz-search','2026-01-01'`, recordingRow, occurrence, first, legacyRaw, recording)
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,artist_id,event_id,kind,instance,value,source,observed_at) SELECT 1,?,(SELECT event_id FROM ingest_events WHERE receipt_id=?),'mbid',?,?,'musicbrainz-search','2026-01-01'`, artist, first, legacyRaw, artistID)
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,mbid,partial) SELECT 1,id,?,?,0 FROM metadata_sources WHERE instance=?`, occurrence, uuidBytes(recording), legacyRaw)
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,release_id,mbid,partial) SELECT 1,id,?,?,0 FROM metadata_sources WHERE instance=?`, release, uuidBytes(releaseID), legacyRaw)
	execSQL(t, s, `INSERT INTO metadata_retries(profile_id,occurrence_id,source_id) SELECT 1,?,id FROM metadata_sources WHERE instance=?`, occurrence, legacyRaw)

	worked, err := s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.True(t, worked)
	require.Zero(t, calls, "legacy rows must answer both chains without consulting the mirror again")

	// Values and marks survive untouched; only the stale retry mark is cleared through the key.
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM descriptive_metadata`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM metadata_values`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM metadata_retries`))
	require.Equal(t, legacyRaw, scalarStr(t, s, `SELECT instance FROM metadata_sources WHERE source=?`, enrichment.MusicBrainzDescriptor.Source),
		"the read-side treatment never rewrites stored rows")
	require.Equal(t, enrichment.InstanceKey(clean), scalarStr(t, s, `SELECT coalesce(instance,'') FROM enrichment_jobs WHERE receipt_id=?`, first),
		"the closed job records the credential-free key")

	// A second track with only a no-data mark: the health center still covers the current instance.
	snap2 := ingest.Snapshot{Title: "Marked song", Artist: "Marked artist", Release: "Marked album", Recording: recording, ArtistMBIDs: []string{artistID}}
	second := admitOccurrenceFixture(t, s, snap2, 1700008100, "legacy-2")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	var occurrence2, artist2 int64
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id FROM ingest_events WHERE receipt_id=?`, second).Scan(&occurrence2))
	require.NoError(t, s.db.QueryRow(`SELECT artist_id FROM artist_aliases WHERE alias=?`, snap2.Artist).Scan(&artist2))
	execSQL(t, s, `INSERT INTO enrichment_absences(profile_id,source_id,occurrence_id,mbid,partial) SELECT 1,id,?,?,0 FROM metadata_sources WHERE instance=?`, occurrence2, uuidBytes(recording), legacyRaw)
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) SELECT 1,?,id,'tag','Live','2026-01-01' FROM metadata_sources WHERE instance=?`, artist2, legacyRaw)
	worked, err = s.ResolveNextEnrichmentChain(t.Context(), registry)
	require.NoError(t, err)
	require.True(t, worked)
	require.Zero(t, calls)

	page, err := s.EnrichmentAbsences(t.Context(), 1, 1)
	require.NoError(t, err)
	marked := false
	// Cross-level data moves this marked occurrence into partial coverage (ISSUE-265).
	for _, item := range append(page.Items, page.Partial...) {
		if item.ID != occurrence2 || item.Kind != db.EnrichmentAbsenceTrack {
			continue
		}
		for _, source := range item.Sources {
			if source.Source == enrichment.MusicBrainzDescriptor.Source {
				marked = source.Marked
			}
		}
	}
	require.True(t, marked, "a mark recorded under the raw legacy URL covers the current instance")
}

// TestMusicBrainzExportNeverLeaksTheInstance covers the export: even a legacy row recorded with a
// credential URL exports only the ordinal instance, never the URL itself.
func TestMusicBrainzExportNeverLeaksTheInstance(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	credential := "usuario:senha-ficticia"
	legacyRaw := "https://" + credential + "@mirror.example.com/mbz"
	snap := ingest.Snapshot{Title: "Export song", Artist: "Export artist", Release: "Export album"}
	receipt := admitOccurrenceFixture(t, s, snap, 1700008400, "export-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	var occurrence, recordingRow int64
	require.NoError(t, s.db.QueryRow(`SELECT occurrence_id,recording_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&occurrence, &recordingRow))
	recording := "11111111-1111-4111-8111-111111111111"
	execSQL(t, s, `INSERT INTO metadata_values(profile_id,recording_id,occurrence_id,event_id,kind,instance,value,source,observed_at) SELECT 1,?,?,(SELECT event_id FROM ingest_events WHERE receipt_id=?),'mbid',?,?,'musicbrainz-search','2026-01-01'`, recordingRow, occurrence, receipt, legacyRaw, recording)

	page, err := s.GetExportPage(t.Context(), db.GetExportPageOpts{ProfileID: 1, Limit: 20})
	require.NoError(t, err)
	var event string
	require.NoError(t, s.db.QueryRow(`SELECT event_id FROM ingest_events WHERE receipt_id=?`, receipt).Scan(&event))
	var item *db.ExportItem
	for _, row := range page {
		if row.Cursor == event {
			item = row
		}
	}
	require.NotNil(t, item)
	require.NotEmpty(t, item.RecordingDeclarations)
	for _, declaration := range item.RecordingDeclarations {
		require.NotContains(t, declaration.Instance, credential)
		require.NotContains(t, declaration.Instance, "://")
	}
	encoded, err := json.Marshal(item)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), credential)
	require.NotContains(t, string(encoded), "mirror.example.com")
}

// scalarStr reads one TEXT column.
func scalarStr(t *testing.T, s *Sqlite, query string, args ...any) string {
	t.Helper()
	var value string
	require.NoError(t, s.db.QueryRow(query, args...).Scan(&value))
	return value
}

// uuidBytes returns the 16-byte form the enrichment_absences BLOB columns store.
func uuidBytes(raw string) []byte {
	id := uuid.MustParse(raw)
	return id[:]
}
