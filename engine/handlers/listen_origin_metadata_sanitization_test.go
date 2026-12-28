package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestLiveOriginPreservesServiceAndSanitizesURL exercises the API decoder and adapter with a synthetic HTTP request only.
func TestLiveOriginPreservesServiceAndSanitizesURL(t *testing.T) {
	r := httptest.NewRequest("POST", "/1/submit-listens", strings.NewReader(`{"listen_type":"single","payload":[{"listened_at":1700000000,"track_metadata":{"artist_name":"Fictional artist","track_name":"Fictional track","additional_info":{"music_service":"spotify.com","music_service_name":"Declared Spotify","original_submission_client":"Original fictional client","submission_client":"listenbrainz","origin_url":"https://user:password@fictional.example/track?token=synthetic"}}}]}`))
	req, err := decodeListenRequest(r.Body)
	require.NoError(t, err)
	batch, err := listenIngestBatch(1, req, "synthetic-key", time.Now())
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	s := batch.Items[0].Snapshot
	require.Equal(t, "spotify.com", s.MusicService)
	require.Equal(t, "Declared Spotify", s.MusicServiceName)
	require.Equal(t, "Original fictional client", s.OriginalSubmissionClient)
	require.Equal(t, "https://fictional.example/track", s.OriginURL)
	require.Equal(t, "listenbrainz", s.Client)
	require.Equal(t, "Spotify", ingest.ListenOrigin(s))
}
