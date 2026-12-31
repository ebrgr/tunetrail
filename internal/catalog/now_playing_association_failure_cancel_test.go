package catalog_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/testfixtures"

	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/stretchr/testify/require"
)

var errAssociation = errors.New("simulated album association failure")

type failedAlbumLink struct{ *sqlite.Sqlite }

// AddArtistsToAlbum injects a failure after catalog association.
func (s failedAlbumLink) AddArtistsToAlbum(context.Context, db.AddArtistsToAlbumOpts) error {
	return errAssociation
}

// TestAlbumAssociationFailureKeepsSubmittedLabels shows the playback although its resolution fails,
// and records no listen (#102).
func TestAlbumAssociationFailureKeepsSubmittedLabels(t *testing.T) {
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(context.Background())
	testfixtures.Profile(t, s, 1, "alpha", "Alpha", 1)
	t.Cleanup(func() { memkv.Store.Delete(listening.NowPlayingKey(1)) })
	memkv.Store.Delete(listening.NowPlayingKey(1))
	err = catalog.PublishAndResolve(context.Background(), failedAlbumLink{s}, catalog.SubmitListenOpts{MbzCaller: &mbz.MbzErrorCaller{}, Artist: "Test artist", TrackTitle: "Test track", ReleaseTitle: "Test album", Time: time.Unix(1700000000, 0), ProfileID: 1, SkipCacheImage: true})
	require.ErrorIs(t, err, errAssociation)
	playing, err := listening.ReadNowPlaying(db.WithProfile(context.Background(), 1), s)
	require.NoError(t, err)
	require.True(t, playing.CurrentlyPlaying)
	require.Zero(t, playing.Track.ID)
	require.Equal(t, "Test track", playing.Track.Title)
	n, err := s.ProfileListenCount(context.Background(), 1)
	require.NoError(t, err)
	require.Zero(t, n)
}
