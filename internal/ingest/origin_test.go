package ingest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/stretchr/testify/require"
)

// TestOriginEvidence087 preserves declared text but bounds and strips credential-bearing URL components.
func TestOriginEvidence087(t *testing.T) {
	var meta listenbrainz.LbzTrackMeta
	require.NoError(t, json.Unmarshal([]byte(`{"artist_name":"Fictional artist","track_name":"Fictional song","additional_info":{"music_service":"SpOtIfY.CoM","music_service_name":"Declared Service","original_submission_client":"Original player","media_player":"BrainzPlayer","submission_client":"listenbrainz","origin_url":"https://user:password@fictional.example/track/123?token=secret#credential"}}`), &meta))
	s := ListenBrainzSnapshot(meta)
	require.Equal(t, "SpOtIfY.CoM", s.MusicService)
	require.Equal(t, "Declared Service", s.MusicServiceName)
	require.Equal(t, "Original player", s.OriginalSubmissionClient)
	require.Equal(t, "https://fictional.example/track/123", s.OriginURL)
	require.Equal(t, "Spotify", ListenOrigin(s))
	require.Equal(t, "BrainzPlayer", s.Client)
	for _, raw := range []string{"javascript:alert(1)", "file:///private/track", "https://fictional.example/" + strings.Repeat("a", 2048), "https://fictional.example/\nsecret", "https://fictional.example/" + strings.Repeat("é", 600)} {
		require.Empty(t, SafeOriginURL(raw))
	}
	old := s
	old.MusicService = ""
	old.MusicServiceName = ""
	old.OriginalSubmissionClient = ""
	old.OriginURL = ""
	oldItem := Item{Snapshot: old}
	item := Item{Snapshot: s}
	_, oldDigest := oldItem.Encode()
	require.Equal(t, oldDigest, item.DigestV4())
	_, newDigest := item.Encode()
	require.NotEqual(t, oldDigest, newDigest, "raw evidence is integrity-bound by v5")
}
