package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestSaveOnlyIfAbsent102 refuses entries that match the caller's lookup and leaves nothing behind.
func TestSaveOnlyIfAbsent102(t *testing.T) {
	s, err := NewInMemory()
	require.NoError(t, err)
	defer s.Close(t.Context())
	ctx := t.Context()
	artistID, releaseID, recordingID := uuid.New(), uuid.New(), uuid.New()
	artist, err := s.SaveArtist(ctx, db.SaveArtistOpts{Name: "Fictional Artist", OnlyIfAbsent: true})
	require.NoError(t, err)
	artists := []int32{artist.ID}
	lookup := &db.GetAlbumOpts{ArtistIDs: artists, Titles: []string{"Album"}}
	album, err := s.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Album", ArtistIDs: artists, MusicBrainzID: releaseID, OnlyIfAbsent: lookup})
	require.NoError(t, err)
	_, err = s.SaveTrack(ctx, db.SaveTrackOpts{Title: "Track", AlbumID: album.ID, ArtistIDs: artists, RecordingMbzID: recordingID, OnlyIfAbsent: true})
	require.NoError(t, err)

	for name, opts := range map[string]db.SaveArtistOpts{
		"name":           {Name: "Fictional Artist"},
		"unbound artist": {Name: "Other", Aliases: []string{"Fictional Artist"}, MusicBrainzID: uuid.New()},
	} {
		opts.OnlyIfAbsent = true
		_, err = s.SaveArtist(ctx, opts)
		require.ErrorIs(t, err, db.ErrCatalogChanged, name)
	}
	// The repeated lookup uses the name as received, or a padded one could never be saved.
	_, err = s.SaveArtist(ctx, db.SaveArtistOpts{Name: " Fictional Artist", OnlyIfAbsent: true})
	require.NoError(t, err)
	require.NoError(t, s.DeleteArtist(ctx, artist.ID+1))
	_, err = s.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Album", ArtistIDs: artists, OnlyIfAbsent: lookup})
	require.ErrorIs(t, err, db.ErrCatalogChanged)
	_, err = s.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Other", ArtistIDs: artists, MusicBrainzID: releaseID, OnlyIfAbsent: &db.GetAlbumOpts{ArtistIDs: artists, Titles: []string{"Other"}}})
	require.ErrorIs(t, err, db.ErrCatalogChanged)
	_, err = s.SaveTrack(ctx, db.SaveTrackOpts{Title: "Track", AlbumID: album.ID, ArtistIDs: artists, OnlyIfAbsent: true})
	require.ErrorIs(t, err, db.ErrCatalogChanged)
	_, err = s.SaveTrack(ctx, db.SaveTrackOpts{Title: "Other", AlbumID: album.ID, ArtistIDs: artists, RecordingMbzID: recordingID, OnlyIfAbsent: true})
	require.ErrorIs(t, err, db.ErrCatalogChanged)
	for table, want := range map[string]int{"artists": 1, "releases": 1, "tracks": 1, "recordings": 1} {
		got, err := s.Count("SELECT count(*) FROM " + table)
		require.NoError(t, err)
		require.Equal(t, want, got, table)
	}

	// A confirmed edition stays separate from an album bound to another release ID.
	_, err = s.SaveAlbum(ctx, db.SaveAlbumOpts{Title: "Album", ArtistIDs: artists, MusicBrainzID: uuid.New(),
		OnlyIfAbsent: &db.GetAlbumOpts{ArtistIDs: artists, Titles: []string{"Album"}, WithoutReleaseMBID: true}})
	require.NoError(t, err)
	// So does a homonym of an artist bound to another MusicBrainz ID.
	require.NoError(t, s.UpdateArtist(ctx, db.UpdateArtistOpts{ID: artist.ID, MusicBrainzID: artistID}))
	_, err = s.SaveArtist(ctx, db.SaveArtistOpts{Name: "Fictional Artist", MusicBrainzID: artistID, OnlyIfAbsent: true})
	require.ErrorIs(t, err, db.ErrCatalogChanged)
	_, err = s.SaveArtist(ctx, db.SaveArtistOpts{Name: "Fictional Artist", MusicBrainzID: uuid.New(), OnlyIfAbsent: true})
	require.NoError(t, err)
}
