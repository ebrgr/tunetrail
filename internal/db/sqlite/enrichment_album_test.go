package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/mbz"
)

const (
	declaredAlbum = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	otherAlbum    = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

// albumDeclaration is the album ID a source found for the album of the track.
func albumDeclaration(value string) enrichment.Declaration {
	return enrichment.Declaration{Entity: "release", Field: "musicbrainz_id", Value: value, Source: enrichment.SubsonicDescriptor.Source, ObservedAt: time.Now().UTC()}
}

// TestAlbumIDIsDeclaredPerProfile stores the album ID a source found as a declaration of the
// profile, hands it to the lookups of the other tracks and never touches the shared album row.
func TestAlbumIDIsDeclaredPerProfile(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var known []string
	answer := declaredAlbum
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(enrichment.SubsonicDescriptor, chainProvider{"nav-instance", func(_ context.Context, req enrichment.Request) enrichment.Result {
		if req.Chain != enrichment.ChainIdentity {
			return enrichment.Result{Status: enrichment.Absent}
		}
		known = append(known, req.ReleaseMBID)
		require.False(t, req.ByAlbum, "a new listen is not resolved by album")
		return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{albumDeclaration(answer)}}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	listen := func(snapshot ingest.Snapshot, stamp int64, key string) string {
		receipt := admitOccurrenceFixture(t, s, snapshot, stamp, key)
		resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
		_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
		require.NoError(t, err)
		return receipt
	}
	declared := `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND kind='mbid' AND release_id IS NOT NULL`
	first := listen(ingest.Snapshot{Title: "One", Artist: "Album artist", Release: "Declared album"}, 1700030000, "album-1")
	require.Equal(t, 1, scalar(t, s, declared+` AND value=? AND source=? AND recording_id IS NULL AND artist_id IS NULL`, declaredAlbum, enrichment.SubsonicDescriptor.Source))
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM releases WHERE musicbrainz_id IS NOT NULL`), "an inferred ID never reaches the shared album")

	// The second track of the album starts from the declared ID and adds no second row.
	listen(ingest.Snapshot{Title: "Two", Artist: "Album artist", Release: "Declared album"}, 1700030100, "album-2")
	require.Equal(t, []string{"", declaredAlbum}, known)
	require.Equal(t, 1, scalar(t, s, declared))

	// Another profile does not see it.
	var c enrichmentClaim
	require.NoError(t, s.db.QueryRow(`SELECT profile_id,occurrence_id FROM ingest_events WHERE receipt_id=?`, first).Scan(&c.profile, &c.occurrence))
	_, id, err := s.knownRelease(t.Context(), c, ingest.Snapshot{})
	require.NoError(t, err)
	require.Equal(t, declaredAlbum, id.String())
	c.profile = 2
	_, id, err = s.knownRelease(t.Context(), c, ingest.Snapshot{})
	require.NoError(t, err)
	require.Zero(t, id)

	// Two different declared IDs are a conflict: none is used.
	answer = otherAlbum
	listen(ingest.Snapshot{Title: "Three", Artist: "Album artist", Release: "Declared album"}, 1700030200, "album-3")
	require.Equal(t, 2, scalar(t, s, declared))
	c.profile = 1
	_, id, err = s.knownRelease(t.Context(), c, ingest.Snapshot{})
	require.NoError(t, err)
	require.Zero(t, id)
}

// TestAlbumIDNeverReplacesAKnownOne keeps the ID the listen carried and the ID of the catalog.
func TestAlbumIDNeverReplacesAKnownOne(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	var known []string
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(enrichment.SubsonicDescriptor, chainProvider{"nav-instance", func(_ context.Context, req enrichment.Request) enrichment.Result {
		if req.Chain != enrichment.ChainIdentity {
			return enrichment.Result{Status: enrichment.Absent}
		}
		known = append(known, req.ReleaseMBID)
		return enrichment.Result{Status: enrichment.Found, Declarations: []enrichment.Declaration{albumDeclaration(declaredAlbum)}}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	// The listen carried its own album ID.
	admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Received", Artist: "Album artist", Release: "Received album", ReleaseMBID: otherAlbum}, 1700031000, "received-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	_, err := s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	// The catalog already has an ID for the album.
	receipt := admitOccurrenceFixture(t, s, ingest.Snapshot{Title: "Catalogued", Artist: "Album artist", Release: "Catalogued album"}, 1700031100, "catalogued-1")
	resolveOccurrenceFixture(t, s, &mbz.MbzErrorCaller{})
	execSQL(t, s, `UPDATE releases SET musicbrainz_id=? WHERE id=(SELECT o.release_id FROM occurrences o JOIN ingest_events e ON e.occurrence_id=o.id WHERE e.receipt_id=?)`, otherAlbum, receipt)
	_, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.Equal(t, []string{otherAlbum, otherAlbum}, known)
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND value=?`, declaredAlbum))
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM releases WHERE musicbrainz_id=?`, declaredAlbum))
}
