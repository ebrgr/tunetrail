package sqlite

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/stretchr/testify/require"
)

// issue240Isolation checks classification and activation against one unrelated album value.
func issue240Isolation(t *testing.T, valueProfile int32, valueSource, valueInstance string) {
	t.Helper()
	s := convertedOccurrenceFixture(t)
	calls := 0
	p := chainProvider{"nav-instance", func(context.Context, enrichment.Request) enrichment.Result {
		calls++
		return enrichment.Result{Status: enrichment.Failed}
	}}
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, p))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	snapshot := ingest.Snapshot{Title: "Isolation", Artist: "Isolation artist", Release: "Isolation album"}
	receipt := admitOccurrenceFixture(t, s, snapshot, 1700040000, "isolation-240")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	c, err := s.claimEnrichment(t.Context())
	require.NoError(t, err)
	require.Equal(t, receipt, c.receipt)
	if valueProfile != 1 {
		testfixtures.Profile(t, s, int(valueProfile), "isolation-other", "Other", 1)
		_, err := s.AdmitOccurrence(t.Context(), ingest.Batch{ProfileID: valueProfile, Source: ingest.ShadowSourceListenBrainz, Operation: "single", ClientKey: "other-240", ReceivedAt: time.Now(), Items: []ingest.Item{{ListenedAt: time.Unix(1700040100, 0), Snapshot: snapshot}}})
		require.NoError(t, err)
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	}
	var release int64
	require.NoError(t, s.db.QueryRow(`SELECT release_id FROM occurrences WHERE id=?`, c.occurrence).Scan(&release))
	execSQL(t, s, `INSERT INTO metadata_sources(source,instance) VALUES(?,?)`, valueSource, valueInstance)
	execSQL(t, s, `INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at) SELECT ?,?,id,'genre','Rock','2026-01-01' FROM metadata_sources WHERE source=? AND instance=?`, valueProfile, release, valueSource, valueInstance)
	err = s.withIngestWriter(t.Context(), func(tx *sql.Conn) error {
		return storeEnrichmentAbsence(t.Context(), tx, c, enrichment.SubsonicDescriptor.Source, p.Instance(), enrichment.MetadataTarget{Entity: "recording"}, false)
	})
	require.NoError(t, err)
	require.Zero(t, scalar(t, s, `SELECT partial FROM enrichment_absences WHERE profile_id=1 AND occurrence_id=?`, c.occurrence), "another scope must not classify the answer as partial")
	// A partial mark without matching values must not suppress the provider call.
	execSQL(t, s, `UPDATE enrichment_absences SET partial=1 WHERE profile_id=1 AND occurrence_id=?`, c.occurrence)
	_, _, err = s.runEnrichmentStep(t.Context(), &c, enrichment.SubsonicDescriptor, p, enrichment.ChainMetadata)
	require.NoError(t, err)
	require.Equal(t, 1, calls, "another scope must not activate a partial marker")
}

// TestAlbumValueProfileIsolation excludes album values belonging to another profile.
func TestAlbumValueProfileIsolation(t *testing.T) {
	issue240Isolation(t, 240, enrichment.SubsonicDescriptor.Source, "nav-instance")
}

// TestAlbumValueSourceIsolation excludes other sources and Navidrome instances.
func TestAlbumValueSourceIsolation(t *testing.T) {
	t.Run("source", func(t *testing.T) { issue240Isolation(t, 1, enrichment.MusicBrainzDescriptor.Source, "nav-instance") })
	t.Run("instance", func(t *testing.T) { issue240Isolation(t, 1, enrichment.SubsonicDescriptor.Source, "other-instance") })
}
