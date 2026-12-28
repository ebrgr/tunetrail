package importer_test

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestListenBrainzFileOrigin087 verifies the actual upload/import adapter keeps synthetic raw origin evidence.
func TestListenBrainzFileOrigin087(t *testing.T) {
	store := freshStore(t)
	path := filepath.Join(t.TempDir(), "fictional-listenbrainz.zip")
	f, err := os.Create(path)
	require.NoError(t, err)
	z := zip.NewWriter(f)
	member, err := z.Create("listens/2024/1.jsonl")
	require.NoError(t, err)
	_, err = member.Write([]byte(`{"listened_at":1700000000,"track_metadata":{"artist_name":"Fictional artist","track_name":"Fictional track","additional_info":{"music_service":"spotify.com","music_service_name":"Declared Spotify","original_submission_client":"Original fictional client","submission_client":"listenbrainz","origin_url":"https://user:password@fictional.example/track?token=synthetic"}}}` + "\n"))
	require.NoError(t, err)
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())
	_, err = upload(t, store, "listenbrainz", path)
	require.NoError(t, err)
	require.Len(t, store.batches, 1)
	require.Len(t, store.batches[0].Items, 1)
	s := store.batches[0].Items[0].Snapshot
	require.Equal(t, "spotify.com", s.MusicService)
	require.Equal(t, "Declared Spotify", s.MusicServiceName)
	require.Equal(t, "Original fictional client", s.OriginalSubmissionClient)
	require.Equal(t, "https://fictional.example/track", s.OriginURL)
	require.Equal(t, "listenbrainz", s.Client)
	require.Equal(t, "Spotify", ingest.ListenOrigin(s))
}
