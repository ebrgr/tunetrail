package sqlite

import (
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestListenBrainz321Statistics compares tuple aggregation with the pinned upstream recording/artist jobs.
func TestListenBrainz321Statistics(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `UPDATE listens SET listened_at=1700000000;
  INSERT INTO tracks(id,release_id,duration) VALUES(3,1,180);
  INSERT INTO track_aliases VALUES(3,'one','User',1);
  INSERT INTO artist_tracks VALUES(1,3,1);
  UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences WHERE id=1) WHERE id=3;
  UPDATE artists SET musicbrainz_id='31234567-89ab-cdef-3123-456789abcdef' WHERE id=1;
  UPDATE releases SET musicbrainz_id='11234567-89ab-cdef-1123-456789abcdef' WHERE id=1;
  UPDATE recordings SET musicbrainz_id='01234567-89ab-cdef-0123-456789abcdef' WHERE id=(SELECT recording_id FROM occurrences WHERE id=1);
  INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,3,1700000001),(2,3,1700000001);`)
	ctx := db.WithProfile(t.Context(), 1)
	tf := db.Timeframe{From: time.Unix(1699999999, 0), To: time.Unix(1700000002, 0), Resolved: true}
	rows, err := s.ListenBrainzStatistics(ctx, "recordings", tf, 1000, 0)
	require.NoError(t, err)
	require.EqualValues(t, 2, rows.Total)
	require.Len(t, rows.Items, 2)
	first := rows.Items[0]
	require.Equal(t, float64(2), first["listen_count"])
	require.Equal(t, "01234567-89ab-cdef-0123-456789abcdef", first["recording_mbid"])
	require.Equal(t, "11234567-89ab-cdef-1123-456789abcdef", first["release_mbid"])
	require.Equal(t, []any{"31234567-89ab-cdef-3123-456789abcdef"}, first["artist_mbids"])
	empty, err := s.ListenBrainzStatistics(ctx, "recordings", tf, 1000, 10001)
	require.NoError(t, err)
	require.EqualValues(t, 2, empty.Total)
	require.Empty(t, empty.Items)
	// Unknown credits still contribute their names; no catalog artist or ID is fabricated.
	execSQL(t, s, `INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(3,1,'Fictional guest');`)
	artists, err := s.ListenBrainzStatistics(ctx, "artists", tf, 1000, 0)
	require.NoError(t, err)
	require.EqualValues(t, 3, artists.Total)
	found := false
	for _, item := range artists.Items {
		if item["artist_name"] == "Fictional guest" {
			found = true
			require.Nil(t, item["artist_mbid"])
			require.Nil(t, item["artist_mbids"])
			require.Equal(t, float64(1), item["listen_count"])
		}
		if item["artist_name"] == "One" {
			// The Pano client reads the plural list; the singular key stays for upstream parity.
			require.Equal(t, "31234567-89ab-cdef-3123-456789abcdef", item["artist_mbid"])
			require.Equal(t, []any{"31234567-89ab-cdef-3123-456789abcdef"}, item["artist_mbids"])
		}
	}
	require.True(t, found)
	// A different profile sees its own counts even when the same occurrences are shared.
	count, err := s.ListenBrainzListenCount(db.WithProfile(t.Context(), 2))
	require.NoError(t, err)
	require.EqualValues(t, 3, count)
}

// TestListenBrainz347Aggregation checks album tuple grouping and dated UTC buckets using SELECT only.
func TestListenBrainz347Aggregation(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `UPDATE listens SET listened_at=1704067199;
 INSERT INTO tracks(id,release_id,duration) VALUES(3,1,180);
 INSERT INTO track_aliases VALUES(3,'Other song','User',1);
 INSERT INTO artist_tracks VALUES(1,3,1);
 INSERT INTO listens(profile_id,track_id,listened_at) VALUES(1,1,1704067200),(1,1,0),(1,3,1704067199);`)
	ctx := db.WithProfile(t.Context(), 1)
	tf := db.Timeframe{From: time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Resolved: true}
	albums, err := s.ListenBrainzStatistics(ctx, "releases", tf, 1000, 0)
	require.NoError(t, err)
	require.EqualValues(t, 2, albums.Total)
	require.EqualValues(t, 3, albums.Items[0]["listen_count"])
	page, err := s.ListenBrainzStatistics(ctx, "releases", tf, 1, 2)
	require.NoError(t, err)
	require.Equal(t, albums.Total, page.Total)
	require.Empty(t, page.Items)
	buckets, err := s.ListenBrainzStatistics(ctx, "activity_year", tf, 1000, 0)
	require.NoError(t, err)
	require.Len(t, buckets.Items, 2)
	require.Equal(t, "2023", buckets.Items[0]["bucket"])
	require.EqualValues(t, 3, buckets.Items[0]["listen_count"])
	require.Equal(t, "2024", buckets.Items[1]["bucket"])
	require.EqualValues(t, 1, buckets.Items[1]["listen_count"])
}
