package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/stretchr/testify/require"
)

// TestListenBrainz338History covers catalog projection, undated exclusion and full tie ordering.
func TestListenBrainz338History(t *testing.T) {
	s := mergeFixture(t)
	execSQL(t, s, `UPDATE listens SET listened_at=1700000000;
 UPDATE artists SET musicbrainz_id='31234567-89ab-cdef-3123-456789abcdef' WHERE id=1;
 UPDATE releases SET musicbrainz_id='11234567-89ab-cdef-1123-456789abcdef' WHERE id=1;
 UPDATE recordings SET musicbrainz_id='01234567-89ab-cdef-0123-456789abcdef' WHERE id=(SELECT recording_id FROM occurrences WHERE id=1);
 UPDATE occurrences SET track_number=3,disc_number=2,track_mbid='41234567-89ab-cdef-3123-456789abcdef' WHERE id=1;
 INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,1700000000,'tie-a'),(1,1,1700000000,'tie-z'),(1,1,1700000001,'newer'),(1,1,0,'undated');`)
	ctx := db.WithProfile(t.Context(), 1)
	before := mergeSnapshot(t, s)
	page, err := s.ListenBrainzHistory(ctx, nil, nil, 100)
	require.NoError(t, err)
	require.Len(t, page.Listens, 5)
	require.EqualValues(t, 1700000000, page.Oldest)
	require.EqualValues(t, 1700000001, page.Latest)
	meta := page.Listens[0]["track_metadata"].(map[string]any)
	require.Equal(t, map[string]any{
		"recording_mbid": "01234567-89ab-cdef-0123-456789abcdef",
		"release_mbid":   "11234567-89ab-cdef-1123-456789abcdef",
		"artist_mbids":   []string{"31234567-89ab-cdef-3123-456789abcdef"},
	}, meta["mbid_mapping"])
	require.Equal(t, map[string]any{
		"recording_mbid": "01234567-89ab-cdef-0123-456789abcdef",
		"release_mbid":   "11234567-89ab-cdef-1123-456789abcdef",
		"track_mbid":     "41234567-89ab-cdef-3123-456789abcdef",
		"artist_mbids":   []string{"31234567-89ab-cdef-3123-456789abcdef"},
		"duration_ms":    int64(180000), "tracknumber": "3", "discnumber": "2",
	}, meta["additional_info"])
	// Distinct tracks expose stable ordering when timestamps tie.
	execSQL(t, s, `UPDATE occurrences SET presented_title='Two' WHERE id=2`)
	max := int64(1700000001)
	for i := 0; i < 3; i++ {
		tied, err := s.ListenBrainzHistory(ctx, nil, &max, 2)
		require.NoError(t, err)
		require.Equal(t, "Two", tied.Listens[0]["track_metadata"].(map[string]any)["track_name"])
		require.Equal(t, "One", tied.Listens[1]["track_metadata"].(map[string]any)["track_name"])
	}
	// Reads do not change the catalog, history, or schema.
	execSQL(t, s, `UPDATE occurrences SET presented_title=NULL WHERE id=2`)
	require.Equal(t, before, mergeSnapshot(t, s))
	other, err := s.ListenBrainzHistory(db.WithProfile(t.Context(), 2), nil, nil, 100)
	require.NoError(t, err)
	require.Len(t, other.Listens, 2)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.ListenBrainzHistory(cancelled, nil, nil, 100)
	require.ErrorIs(t, err, context.Canceled)
}
