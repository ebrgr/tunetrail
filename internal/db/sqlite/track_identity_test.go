package sqlite

import (
	"context"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestTrackAliasIdentity checks exact aliases, inclusion of artists, and explicit ambiguity.
func TestTrackAliasIdentity(t *testing.T) {
	s := mergeFixture(t)
	ctx := context.Background()
	require.NoError(t, s.SaveTrackAliases(ctx, 1, []string{"Secondary"}, "User"))
	require.NoError(t, s.AddArtistsToTrack(ctx, db.AddArtistsToTrackOpts{TrackID: 1, ArtistIDs: []int32{2}}))
	for _, artists := range [][]int32{{1}, {2}, {1, 2}, {2, 1}, {2, 1, 2}} {
		track, err := s.GetTrack(ctx, db.GetTrackOpts{Title: "Secondary", ReleaseID: 1, ArtistIDs: artists})
		require.NoError(t, err)
		require.EqualValues(t, 1, track.ID)
		require.Equal(t, "One", track.Title)
	}
	_, err := s.GetTrack(ctx, db.GetTrackOpts{Title: "secondary", ReleaseID: 1, ArtistIDs: []int32{1}})
	require.ErrorIs(t, err, db.ErrNotFound)
	_, err = s.GetTrack(ctx, db.GetTrackOpts{Title: "Secondary", ReleaseID: 2, ArtistIDs: []int32{1}})
	require.ErrorIs(t, err, db.ErrNotFound)
	require.NoError(t, s.Exec(`INSERT INTO tracks(id,release_id,duration) VALUES(3,1,180)`))
	require.NoError(t, s.Exec(`INSERT INTO track_aliases VALUES(3,'Secondary','User',1)`))
	require.NoError(t, s.Exec(`INSERT INTO artist_tracks VALUES(1,3,1)`))
	// One primary name wins and two primary names are still ambiguous.
	opts := db.GetTrackOpts{Title: "Secondary", ReleaseID: 1, ArtistIDs: []int32{1}}
	track, err := s.GetTrack(ctx, opts)
	require.NoError(t, err)
	require.EqualValues(t, 3, track.ID)
	require.NoError(t, s.SetPrimaryTrackAlias(ctx, 1, "Secondary"))
	_, err = s.GetTrack(ctx, opts)
	require.ErrorIs(t, err, db.ErrAmbiguousTrack)
}

// TestTrackIdentityRollback preserves identity when a later metadata mutation fails.
func TestTrackIdentityRollback(t *testing.T) {
	s := mergeFixture(t)
	ctx := context.Background()
	id := uuid.New()
	err := s.UpdateTrack(ctx, db.UpdateTrackOpts{ID: 1, MusicBrainzID: id, AddArtists: []int32{999}})
	require.ErrorIs(t, err, db.ErrNotFound)
	track, err := s.GetTrack(ctx, db.GetTrackOpts{ID: 1})
	require.NoError(t, err)
	require.Nil(t, track.MbzID)
	require.NoError(t, s.Exec(`CREATE TRIGGER reject_track_identity BEFORE UPDATE OF musicbrainz_id ON tracks BEGIN SELECT RAISE(ABORT,'injected'); END`))
	require.Error(t, s.UpdateTrack(ctx, db.UpdateTrackOpts{ID: 1, MusicBrainzID: id}))
	track, err = s.GetTrack(ctx, db.GetTrackOpts{ID: 1})
	require.NoError(t, err)
	require.Nil(t, track.MbzID)
}
