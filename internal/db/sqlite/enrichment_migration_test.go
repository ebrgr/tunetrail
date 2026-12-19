package sqlite

import (
	"fmt"
	"testing"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// TestMusicBrainzRegistryAcquiresMetadataChain retains the owner's choices when a registered provider
// gains a chain.
func TestMusicBrainzRegistryAcquiresMetadataChain(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	execSQL(t, s, `INSERT INTO enrichment_providers(id,enabled,available,priority,identity,metadata,eligibility) VALUES('musicbrainz',0,1,37,1,0,'configured')`)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, nil))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_providers WHERE id='musicbrainz' AND enabled=0 AND priority=37 AND identity=1 AND metadata=1`))
}

// TestBootstrapRejectsNewerSchema refuses a database written by a later release without changing it.
func TestBootstrapRejectsNewerSchema(t *testing.T) {
	dir := t.TempDir()
	path, err := bootstrap(dir, true)
	require.NoError(t, err)
	db, err := openExisting(path)
	require.NoError(t, err)
	execSQL(t, &Sqlite{db: db}, `INSERT INTO goose_db_version(version_id,is_applied) VALUES(?,1)`, currentSchemaVersion+1)
	require.NoError(t, db.Close())
	_, err = bootstrap(dir, false)
	require.ErrorContains(t, err, fmt.Sprintf("unsupported schema version %d", currentSchemaVersion+1))
}

// TestEnrichmentAbsenceCascade checks each parent and the per-entity uniqueness constraint.
func TestEnrichmentAbsenceCascade(t *testing.T) {
	s, _, _ := migrationDB(t, currentSchemaVersion)
	testfixtures.Profile(t, s, 1, "absence-v27", "Absence", 100)
	execSQL(t, s, `INSERT INTO metadata_sources VALUES(1,'fixture','instance');
 INSERT INTO recordings(id) VALUES(1); INSERT INTO occurrences(id,recording_id,presented_title) VALUES(1,1,'Track');
 INSERT INTO releases(id) VALUES(1); INSERT INTO artists(id) VALUES(1);
 INSERT INTO enrichment_absences(profile_id,id,source_id,occurrence_id) VALUES(1,1,1,1);
 INSERT INTO enrichment_absences(profile_id,id,source_id,release_id) VALUES(1,2,1,1);
 INSERT INTO enrichment_absences(profile_id,id,source_id,artist_id) VALUES(1,3,1,1);`)
	_, err := s.db.Exec(`INSERT INTO enrichment_absences(profile_id,id,source_id,artist_id) VALUES(1,4,1,1)`)
	require.Error(t, err)
	execSQL(t, s, `DELETE FROM artists WHERE id=1`)
	require.Equal(t, 2, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	execSQL(t, s, `DELETE FROM releases WHERE id=1`)
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	execSQL(t, s, `DELETE FROM occurrences WHERE id=1`)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	execSQL(t, s, `INSERT INTO artists(id) VALUES(2);
 INSERT INTO enrichment_absences(profile_id,id,source_id,artist_id) VALUES(1,5,1,2);
 DELETE FROM metadata_sources WHERE id=1`)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
	execSQL(t, s, `INSERT INTO metadata_sources VALUES(2,'fixture','instance');
 INSERT INTO enrichment_absences(profile_id,id,source_id,artist_id) VALUES(1,6,2,2);
 DELETE FROM listening_profiles WHERE id=1`)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM enrichment_absences`))
}
